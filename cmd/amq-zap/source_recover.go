package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// recoverSource resumes only durable post-grant steps. Earlier states require
// an explicit pre-grant abort; recovery never guesses whether a lost prepare
// reached the peer. A source seal remains the immutable lineage for a return.
func recoverSource(ctx context.Context, root, tx string) (zaptx.View, error) {
	e, err := zaptx.ReadSourceEvidence(root, tx)
	if err != nil {
		return zaptx.View{}, err
	}
	switch e.View.Phase {
	case "granted":
	case "acked":
		if err := zaptx.FinishSource(root, tx); err != nil {
			return zaptx.View{}, err
		}
		return zaptx.Read(root, tx)
	case "aborted":
		if err := abortSource(ctx, root, tx); err != nil {
			return zaptx.View{}, err
		}
		return zaptx.Read(root, tx)
	default:
		return zaptx.View{}, fmt.Errorf("%w: source phase %s requires pre-grant resolution", zaptx.ErrJournal, e.View.Phase)
	}
	slot, err := zapslot.Load(e.Begin.Env)
	if err != nil {
		return zaptx.View{}, err
	}
	if slot.Root != root || slot.Control == "" || slot.PeerHostID != e.Begin.Peer || slot.Incarnation != e.Begin.SrcSlot {
		return zaptx.View{}, zaptx.ErrUnauthorized
	}
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil || identity != slot.RootIdentity {
		return zaptx.View{}, zaptx.ErrUnauthorized
	}
	h := zaptx.Hello{Proto: 1, Env: e.Begin.Env, Role: zaptx.Source, Tx: tx, SrcSlot: e.Begin.SrcSlot, DstSlot: e.Begin.DstSlot, Epoch: e.Begin.Epoch, Predecessor: e.Begin.Predecessor, Nonce: e.Begin.Nonce, Versions: zapwire.LocalVersions(version)}
	err = zapwire.DialConfigured(ctx, root, slot.PeerHostID, func(ctx context.Context, conn zaptx.Peer) error {
		if _, err := conn.Hello(ctx, h); err != nil {
			return err
		}
		return resumeGrantedSource(ctx, conn, root, e)
	})
	if err != nil {
		return zaptx.View{}, fmt.Errorf("recover source %s: %w", tx, err)
	}
	return zaptx.Read(root, tx)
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
	if sourceCrashPoint != nil {
		if err := sourceCrashPoint("activated"); err != nil {
			return err
		}
	}
	if err := conn.Ack(ctx, e.View.Tx); err != nil {
		return err
	}
	return zaptx.CompleteSourceAck(root, e.View.Tx)
}

func abortSource(ctx context.Context, root, tx string) error {
	return abortSourceDial(ctx, root, tx, zapwire.DialConfigured)
}

func abortSourceDial(ctx context.Context, root, tx string, dial func(context.Context, string, string, func(context.Context, zaptx.Peer) error) error) error {
	e, err := zaptx.ReadSourceEvidence(root, tx)
	if err != nil {
		return err
	}
	if !e.View.CanAbort() && e.View.Phase != "aborted" {
		return zaptx.ErrConflict
	}
	if e.View.Phase != "aborted" {
		if err := zaptx.Append(root, tx, zaptx.Record{Phase: "aborted", Reason: "operator"}); err != nil {
			return err
		}
		if sourceCrashPoint != nil {
			if err := sourceCrashPoint("aborted"); err != nil {
				return err
			}
		}
	}
	slot, err := zapslot.Load(e.Begin.Env)
	if err != nil {
		return err
	}
	h := zaptx.Hello{Proto: 1, Env: e.Begin.Env, Role: zaptx.Source, Tx: tx, SrcSlot: e.Begin.SrcSlot, DstSlot: e.Begin.DstSlot, Epoch: e.Begin.Epoch, Predecessor: e.Begin.Predecessor, Nonce: e.Begin.Nonce, Versions: zapwire.LocalVersions(version)}
	// The durable local abort is authoritative. A reachable destination may
	// remove its private staging; an unreachable one retains safe evidence.
	if err := dial(ctx, root, slot.PeerHostID, func(ctx context.Context, conn zaptx.Peer) error {
		if _, err := conn.Hello(ctx, h); err != nil {
			return err
		}
		return conn.Abort(ctx, tx)
	}); err != nil {
		return err
	}
	return zaptx.FinishSource(root, tx)
}

func isSourceRecoveryPhase(view zaptx.View) bool {
	return view.Role == zaptx.Source && (view.Phase == "granted" || view.Phase == "acked" || view.Phase == "aborted")
}

var errSourcePreGrantRecovery = errors.New("source transfer is not granted; resolve it before grant")
