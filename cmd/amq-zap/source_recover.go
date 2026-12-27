package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// Resume the recorded transaction. A durable abort or grant is final.
func recoverSource(ctx context.Context, root, tx string) (zaptx.View, error) {
	return recoverSourceDial(ctx, root, tx, zapwire.DialConfigured)
}

func recoverSourceDial(ctx context.Context, root, tx string, dial sourceDial) (zaptx.View, error) {
	e, err := zaptx.ReadSourceEvidence(root, tx)
	if err != nil {
		return zaptx.View{}, err
	}
	if e.View.PullCaller != "" {
		return zaptx.View{}, pullCallerRemedy(e.Begin.Env, e.View)
	}
	switch e.View.Phase {
	case "fenced", "sealed", "prepared", "granted":
	case "acked", "aborted":
		if err := zaptx.FinishSource(root, tx); err != nil {
			return zaptx.View{}, err
		}
		if e.Unconfirmed {
			if err := confirmSettledAbort(ctx, root, e, dial); err != nil {
				return zaptx.View{}, err
			}
		}
		return zaptx.Read(root, tx)
	case "aborting":
		if err := abortSourceDial(ctx, root, tx, dial); err != nil {
			return zaptx.View{}, err
		}
		return zaptx.Read(root, tx)
	default:
		return zaptx.View{}, errSourcePreGrantRecovery(root, tx)
	}
	err = reconnectSource(ctx, root, e, dial, func(ctx context.Context, conn zaptx.Peer) error {
		if e.View.Phase == "granted" {
			return resumeGrantedSource(ctx, conn, root, e)
		}
		return resumePreGrant(ctx, conn, root, e)
	})
	if err != nil {
		return zaptx.View{}, fmt.Errorf("recover source %s: %w", tx, nameAbort(root, tx, err))
	}
	return zaptx.Read(root, tx)
}

// confirmSettledAbort ends a push on a computer that came back after the owner
// settled the push here. The queue here is released and stays so.
func confirmSettledAbort(ctx context.Context, root string, e zaptx.SourceEvidence, dial sourceDial) error {
	tx, env := e.View.Tx, e.Begin.Env
	register := func(workspace, control string) string {
		return slotAddCommand(env, root, workspace, control, e.SlotPeer) + "; then: " + settledCommand(root, tx)
	}
	slot, err := zapslot.Load(env)
	if errors.Is(err, zaptx.ErrSuperseded) {
		// A fork of this queue also retires the transfer, so recover ends before this.
		return fmt.Errorf("SUPERSEDED: a fork of another queue retired the name %s, so this queue cannot be registered again on this computer, and recover cannot end the transfer to %s", env, e.Begin.Peer)
	}
	if err != nil {
		// A registered slot without its record needs that record, not a slot add.
		if _, registered, indexErr := zapslot.ReadIndex(env); registered || indexErr != nil {
			return zapslot.LoadRefusal(env, err)
		}
	}
	switch {
	case err != nil || slot.Root != root:
		// The workspace went with the slot record. The queue keeps its control folder.
		_, m, statusErr := zapgate.Status(root)
		if statusErr != nil {
			return statusErr
		}
		state, step := "is not registered", "run "
		if err == nil {
			state, step = "now belongs to the queue "+hookfile.ShellQuote(slot.Root), zapslot.RemoveStep(slot)+"; then: "
		}
		return fmt.Errorf("UNSETTLED_STATE: the slot %s %s, and the transfer was to %s. To end it there, with the project folder as DIR, %s%s",
			env, state, e.Begin.Peer, step, register("DIR", m.Control))
	case slot.PeerHostID != e.SlotPeer:
		return fmt.Errorf("UNSETTLED_STATE: the slot %s now names %s, but the transfer was to %s. To end it there, %s; then: %s",
			env, slot.PeerHostID, e.Begin.Peer, zapslot.RemoveStep(slot), register(hookfile.ShellQuote(slot.Workspace), slot.Control))
	}
	if err := reconnectSource(ctx, root, e, dial, func(ctx context.Context, conn zaptx.Peer) error { return conn.Abort(ctx, tx) }); err != nil {
		return fmt.Errorf("UNSETTLED_STATE: %s did not confirm the end of the transfer: %w\n%s", e.Begin.Peer, err, settledStep(root, zaptx.SettledPush{Tx: tx, Peer: e.Begin.Peer}))
	}
	return zaptx.ConfirmLocalAbort(root, tx)
}

// nameAbort adds the command that cancels a transfer which recover could not
// finish. The fence refuses most commands that settle this queue, so the abort
// comes before a step that names one.
func nameAbort(root, tx string, cause error) error {
	view, err := zaptx.Read(root, tx)
	if err != nil || !view.CanAbort() {
		return cause
	}
	abort := "run amq-zap abort --root " + hookfile.ShellQuote(root) + " " + tx
	if blocked := (*unsettledStep)(nil); errors.As(cause, &blocked) {
		return &unsettledStep{blocked.rel, "the queue stays closed until the transfer ends, so to settle this, first " + abort + "; then: " + blocked.step}
	}
	if member := (*membershipError)(nil); errors.As(cause, &member) {
		return fmt.Errorf("the transfer keeps the scope that it started with, so first %s; then: %w", abort, cause)
	}
	if strings.Contains(cause.Error(), "HANDOFF_MISSING: ") {
		return fmt.Errorf("the queue stays closed until the transfer ends, so first %s; then: %w", abort, cause)
	}
	return fmt.Errorf("%w\nTo cancel the transfer, %s", cause, abort)
}

func resumeGrantedSource(ctx context.Context, conn zaptx.Peer, root string, e zaptx.SourceEvidence) error {
	if err := conn.Grant(ctx, e.Grant); err != nil {
		return err
	}
	active, err := conn.Activated(ctx)
	if err != nil {
		return err
	}
	if active.Tx != e.View.Tx || active.Epoch != e.Begin.Epoch {
		return zaptx.ErrConflict
	}
	if err := conn.Ack(ctx, e.View.Tx); err != nil {
		return err
	}
	return zaptx.CompleteSourceAck(root, e.View.Tx)
}

func abortSource(ctx context.Context, root, tx string) error {
	return abortSourceDial(ctx, root, tx, zapwire.DialConfigured)
}

type sourceDial func(context.Context, string, string, func(context.Context, zaptx.Peer) error) error

var errAbortPending = errors.New("UNSETTLED_STATE: source abort requested")

func reconnectSource(ctx context.Context, root string, e zaptx.SourceEvidence, dial sourceDial, run func(context.Context, zaptx.Peer) error) error {
	slot, err := zapslot.Load(e.Begin.Env)
	if err != nil {
		return err
	}
	if slot.Root != root || slot.PeerHostID != e.SlotPeer || slot.Incarnation != e.Begin.SrcSlot {
		return zaptx.ErrUnauthorized
	}
	h := sourceHello(e)
	return dial(ctx, root, e.Begin.Peer, func(ctx context.Context, conn zaptx.Peer) error {
		ok, err := conn.Hello(ctx, h)
		if err != nil {
			return err
		}
		if !maps.Equal(ok.Versions, h.Versions) {
			return zaptx.ErrUnauthorized
		}
		return run(ctx, conn)
	})
}

func abortSourceDial(ctx context.Context, root, tx string, dial sourceDial) error {
	e, err := zaptx.ReadSourceEvidence(root, tx)
	if err != nil {
		return err
	}
	pending := e.View.Phase == "aborting" && e.View.Next == "abort"
	if !e.View.CanAbort() && !pending {
		return zaptx.ErrConflict
	}
	// Repeating the append also syncs a prior interrupted intent before dialing.
	if err := zaptx.Append(root, tx, zaptx.Record{Phase: "aborting"}); err != nil {
		return err
	}
	if err := reconnectSource(ctx, root, e, dial, func(ctx context.Context, conn zaptx.Peer) error { return conn.Abort(ctx, tx) }); err != nil {
		if _, checkErr := zaptx.InspectLocalAbort(root, tx); checkErr == nil {
			if e.View.Pull {
				return fmt.Errorf("UNSETTLED_STATE: abort awaiting peer: %w. On %s, run amq-zap recover --slot %s %s. If the peer is permanently gone, run amq-zap abort --root %s %s --settle-local", err, e.Begin.Peer, e.Begin.Env, tx, hookfile.ShellQuote(root), tx)
			}
			return fmt.Errorf("UNSETTLED_STATE: abort awaiting peer: %w. Retry amq-zap recover --root %s %s. If the peer is permanently gone, run amq-zap abort --root %s %s --settle-local", err, hookfile.ShellQuote(root), tx, hookfile.ShellQuote(root), tx)
		}
		return err
	}
	if err := zaptx.Append(root, tx, zaptx.Record{Phase: "aborted", Reason: zaptx.ReasonPeerConfirmed}); err != nil {
		return err
	}
	return zaptx.FinishSource(root, tx)
}

func isSourceRecoveryPhase(view zaptx.View) bool {
	return view.Role == zaptx.Source && view.Phase != "begin"
}

func errSourcePreGrantRecovery(root, tx string) error {
	return fmt.Errorf("UNSETTLED_STATE: source transfer %s is not granted; run amq-zap abort --root %s %s", tx, hookfile.ShellQuote(root), tx)
}

func pullCallerRemedy(env string, v zaptx.View) error {
	return fmt.Errorf("UNSETTLED_STATE: on %s, run amq-zap recover --slot %s %s", v.PullCaller, env, v.Tx)
}
