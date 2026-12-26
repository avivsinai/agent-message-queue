package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sort"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/commanddial"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapprocess"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

func zapRunPull(args []string, jsonOut bool) int {
	if len(args) != 3 || args[1] != "--from" || fsq.ValidateHandle(args[0]) != nil {
		return reportRootError(errors.New("expected pull ENV --from HOST"), exitcode.ExitUsage, jsonOut)
	}
	peer, err := xferv3.ParseHost(args[2])
	if err != nil {
		return reportRootError(err, exitcode.ExitUsage, jsonOut)
	}
	view, err := pullTransfer(zapCommandContext(), args[0], peer)
	if err != nil {
		code := exitcode.ExitActionRequired
		if errors.Is(err, context.DeadlineExceeded) || commanddial.IsIdleTimeout(err) {
			code = exitcode.ExitTimeout
		}
		return reportRootError(err, code, jsonOut)
	}
	if jsonOut {
		return zapPrintJSON(view)
	}
	fmt.Printf("transfer %s from %s: %s, epoch %d\n", view.Tx, peer.String(), view.Phase, view.Epoch)
	displaced, err := zapPullDisplacedPaths(args[0], view)
	if err != nil {
		return reportRootError(err, exitcode.ExitActionRequired, jsonOut)
	}
	for _, path := range displaced {
		fmt.Printf("displaced worktree copy: %s\n", path)
	}
	return 0
}

func zapPullDisplacedPaths(env string, view zaptx.View) ([]string, error) {
	slot, err := zapslot.Load(env)
	if err != nil {
		return nil, err
	}
	planFile, err := os.Open(filepath.Join(slot.Control, "plans", view.Tx+".json"))
	if err != nil {
		return nil, fmt.Errorf("read activated pull plan: %w", err)
	}
	digest := sha256.New()
	plan, readErr := zaptx.ReadPlan(io.TeeReader(planFile, digest), 16<<20)
	closeErr := planFile.Close()
	if readErr != nil {
		return nil, fmt.Errorf("decode activated pull plan: %w", readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close activated pull plan: %w", closeErr)
	}
	if plan.Tx != view.Tx || hex.EncodeToString(digest.Sum(nil)) != view.Plan {
		return nil, zaptx.ErrConflict
	}
	var displaced []string
	for _, worktree := range plan.Worktrees {
		if worktree.Displaced != "" {
			displaced = append(displaced, worktree.Displaced)
		}
	}
	sort.Strings(displaced)
	return displaced, nil
}

func pullTransfer(ctx context.Context, env string, peer xferv3.Host) (zaptx.View, error) {
	var view zaptx.View
	slot, err := zapslot.Load(env)
	if err != nil {
		return view, err
	}
	unlock, err := zaptx.LockPull(slot.Root)
	if err != nil {
		return view, err
	}
	defer unlock()
	g, m, err := zapgate.Status(slot.Root)
	if err != nil {
		return view, err
	}
	history, err := zaptx.Observe(m, g)
	if err != nil {
		return view, err
	}
	if slot.PeerHostID != peer.String() || history.LastPeer != slot.PeerHostID || !history.Surrendered || history.Epoch == ^uint64(0) || slot.Incarnation != m.Incarnation || slot.Control != m.Control {
		return view, zaptx.ErrUnauthorized
	}
	scope, err := loadPlanScope(ctx, slot.Workspace, env, slot.Root)
	if err != nil {
		return view, err
	}
	if scope.Tracker.Kind != "none" {
		if err := checkTracker(ctx, slot.Workspace, scope.Tracker.Remote, scope.Tracker.Remote != ""); err != nil {
			return view, err
		}
	}
	var tx string
	d := newDestination(ctx, slot)
	d.pull = true
	defer func() { _ = d.Close() }()
	cfg := destinationConfig(d)
	req := zaptx.Pull{Proto: zapwire.Protocol, Env: env, DstSlot: slot.Incarnation, Epoch: history.Epoch, Versions: cfg.Versions}
	err = zapwire.DialConfigured(ctx, slot.Root, slot.PeerHostID, func(ctx context.Context, p zaptx.Peer) error {
		conn, ok := p.(*zapwire.Conn)
		if !ok {
			return zaptx.ErrUnauthorized
		}
		h, err := conn.Pull(ctx, req)
		if err != nil {
			return err
		}
		tx = h.Tx
		if h.Env != env || h.SrcSlot != history.LastRemote || h.DstSlot != req.DstSlot || h.Epoch != req.Epoch+1 || h.Predecessor != history.GrantHash {
			return errors.Join(zaptx.ErrUnauthorized, conn.Refuse("NOT_AUTHORIZED", "pull hello does not match the surrendered slot"))
		}
		if h.TrackerRemote != scope.Tracker.Remote {
			return errors.Join(errors.New("TRACKER_UNAVAILABLE: tracker declaration differs"), conn.Refuse("TRACKER_UNAVAILABLE", "tracker declaration differs"))
		}
		return conn.ReceivePull(ctx, peer, cfg, h)
	})
	if err != nil {
		retry := transferCommand("pull", env, "--from", peer.String(), nil)
		if d.tx != "" || zaptx.ValidTx(tx) && hasPullBegin(slot.Root, tx) {
			err = transferFailure(slot.Root, tx, "this computer", retry, err)
		} else if zaptx.ValidTx(tx) {
			err = fmt.Errorf("transfer %s: %w\nTo try again, run %s", tx, err, retry)
		} else if refusal := (*zapwire.Refusal)(nil); errors.As(err, &refusal) && refusal.Code == "MEMBERSHIP" {
			err = fmt.Errorf("%w\nThe source computer is %s. Settle this there, then run here: %s", err, peer.String(), retry)
		}
		return view, err
	}
	view, err = zaptx.Read(slot.Root, d.tx)
	if err == nil && (view.Phase != "active" || view.Gate != zapgate.StateOpen) {
		err = zaptx.ErrConflict
	}
	return view, err
}

// namePullHandoff says how a pull takes a mailbox that no agent uses. A pull has
// no waiver, and its refusal for a missing handoff names the command to send one.
func namePullHandoff(err error) error {
	var member *membershipError
	if !errors.As(err, &member) || member.kind != "mailbox" {
		return err
	}
	return fmt.Errorf("%w; if no agent uses this mailbox, also send its handoff; a later pull prints the amq send command for it", err)
}

func configurePullSource(ctx context.Context, cfg *zapwire.ServerConfig, slot zapslot.Slot) {
	var src preparedSource
	var recovery *zaptx.SourceEvidence
	cfg.LockPull = func() (func(), error) { return zaptx.LockPull(slot.Root) }
	cfg.AuthorizePull = func(peer string, req zaptx.Pull) (zaptx.Hello, error) {
		var empty zaptx.Hello
		if peer != slot.PeerHostID || !maps.Equal(req.Versions, cfg.Versions) {
			return empty, zaptx.ErrUnauthorized
		}
		if req.Env != slot.Env {
			if _, err := zapslot.Load(req.Env); errors.Is(err, zaptx.ErrSuperseded) {
				return empty, err
			}
			return empty, zaptx.ErrUnauthorized
		}
		if req.ResumeTx != "" {
			e, err := zaptx.PullSourceEvidence(slot.Root, peer, req)
			if err != nil {
				return empty, err
			}
			recovery = &e
			return sourceHello(e), nil
		}
		if req.AbortOnly {
			return empty, zaptx.ErrUnauthorized
		}
		history, err := zaptx.PullHistory(slot.Root, peer, req)
		if err != nil {
			return empty, err
		}
		p := planReport{Peer: peer, Version: version}
		m, err := p.inspectSource(ctx, slot)
		if err != nil {
			return empty, err
		}
		// As in a push, only the slot's first fence needs the process check. No
		// process can start before registration after that check has passed.
		if !history.Fenced {
			if err := zapprocess.CheckWriters(ctx, slot.Root, slot.Created); err != nil {
				return empty, err
			}
		}
		p.Destination.DstSlotIncarnation = req.DstSlot
		p.Destination.Epoch = req.Epoch
		if err := p.settleReceipts(slot); err != nil {
			return empty, err
		}
		if err := p.inspectLocal(ctx, slot, m, nil); err != nil {
			return empty, namePullHandoff(err)
		}
		src, err = prepareSourceHistory(slot, p, history)
		if err != nil {
			return empty, err
		}
		src.pull = true
		if err := src.begin(); err != nil {
			return empty, err
		}
		return src.hello, nil
	}
	cfg.SourceServe = func(ctx context.Context, conn *zapwire.Conn, h zaptx.Hello) error {
		if recovery != nil {
			if recovery.View.Tx != h.Tx {
				return zaptx.ErrConflict
			}
			return settlePullSource(ctx, conn, slot.Root, *recovery)
		}
		if h.Tx != src.hello.Tx || h.Tx == "" {
			return zaptx.ErrConflict
		}
		err := sourceExchange(ctx, conn, slot, src.marker, src.plan, src.hello, nil)
		if errors.Is(err, errAbortPending) {
			e, readErr := zaptx.ReadSourceEvidence(slot.Root, h.Tx)
			if readErr != nil {
				return errors.Join(err, readErr)
			}
			return errors.Join(err, settlePullSource(ctx, conn, slot.Root, e))
		}
		return err
	}
}

// A failed sync may still have committed the reservation.
func hasPullBegin(root, tx string) bool {
	v, err := zaptx.Read(root, tx)
	return err == nil && v.Pull && v.Role == zaptx.Destination
}
