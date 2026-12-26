package main

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/avivsinai/agent-message-queue/internal/commanddial"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

func zapRunPush(args []string, jsonOut bool) int {
	env, peer, waivers, err := parseTransferArgs("push", args)
	if err != nil {
		return reportRootError(err, exitcode.ExitUsage, jsonOut)
	}
	view, err := pushTransfer(zapCommandContext(), env, peer, waivers)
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
	fmt.Printf("transfer %s to %s: %s, epoch %d\n", view.Tx, peer, view.Phase, view.Epoch)
	return 0
}

func pushTransfer(ctx context.Context, env, peer string, waivers map[zapstate.Handoff]bool) (zaptx.View, error) {
	var view zaptx.View
	slot, err := zapslot.Load(env)
	if err != nil {
		return view, err
	}
	if slot.PeerHostID != peer {
		return view, zaptx.ErrUnauthorized
	}
	p, err := planTransfer(ctx, env, peer, waivers, &slot)
	if err != nil {
		return view, err
	}
	src, err := prepareSource(slot, p)
	if err != nil {
		return view, err
	}
	h := src.hello
	if err := src.begin(); err != nil {
		return view, err
	}
	err = zapwire.DialConfigured(ctx, slot.Root, peer, func(ctx context.Context, conn zaptx.Peer) error {
		ok, err := conn.Hello(ctx, h)
		if err != nil {
			return err
		}
		if !maps.Equal(ok.Versions, h.Versions) {
			return errors.New("VERSION_MISMATCH: peer changed during transfer")
		}
		return src.exchange(ctx, conn, waivers)
	})
	if err != nil {
		// Reconnect only after the original transport has released its peer.
		if errors.Is(err, errAbortPending) {
			err = errors.Join(err, abortSource(ctx, slot.Root, h.Tx))
		}
		return view, transferFailure(slot.Root, h.Tx, peer, transferCommand("push", env, "--to", peer, waivers), err)
	}
	return zaptx.Read(slot.Root, h.Tx)
}

// A source records the exact transaction before the peer can reserve a slot.
type preparedSource struct {
	pull    bool
	slot    zapslot.Slot
	marker  zapgate.Marker
	plan    planReport
	history zaptx.History
	hello   zaptx.Hello
}

func prepareSource(slot zapslot.Slot, p planReport) (preparedSource, error) {
	hist, err := zaptx.NextHistory(slot.Root)
	if err != nil {
		return preparedSource{}, err
	}
	return prepareSourceHistory(slot, p, hist)
}

func prepareSourceHistory(slot zapslot.Slot, p planReport, hist zaptx.History) (preparedSource, error) {
	var src preparedSource
	g, m, err := zapgate.Status(slot.Root)
	if err != nil || g != p.Source || m.Incarnation != slot.Incarnation || slot.PeerHostID != p.Peer || slot.Control != m.Control {
		return src, zaptx.ErrConflict
	}
	dst := p.Destination
	enroll := hist.Reclaimed && dst.DstSlotReserved && !dst.Activated && dst.Epoch == 0 && dst.Gate.State == zapgate.StateOpen && dst.Gate.Reason == ""
	if (!enroll && hist.Epoch != dst.Epoch) || hist.Epoch == ^uint64(0) {
		return src, zaptx.ErrConflict
	}
	tx, nonce := hist.PendingTx, ""
	if hist.Pending != nil {
		nonce = hist.Pending.Nonce
	} else {
		tx, err = zapRandomID()
		if err != nil {
			return src, err
		}
		nonce, err = zapRandomID()
		if err != nil {
			return src, err
		}
	}
	h := zaptx.Hello{Proto: 1, Env: slot.Env, Role: zaptx.Source, Tx: tx, SrcSlot: slot.Incarnation, DstSlot: p.Destination.DstSlotIncarnation, Epoch: hist.Epoch + 1, Predecessor: hist.GrantHash, Nonce: nonce, Versions: zapwire.LocalVersions(version), TrackerRemote: p.Scope.Tracker.Remote}
	return preparedSource{slot: slot, marker: m, plan: p, history: hist, hello: h}, nil
}

func (src preparedSource) begin() error {
	slot, h := src.slot, src.hello
	env, peer := slot.Env, slot.PeerHostID
	// Start takes the authenticated counterparty's role, not our outgoing role.
	remote := h
	remote.Role = zaptx.Destination
	start := zaptx.Start
	if src.pull {
		start = zaptx.StartPull
	}
	return start(slot.Root, peer, remote, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		current, err := zapslot.Load(env)
		if err != nil || current != slot {
			return zaptx.Slot{}, zaptx.History{}, zaptx.ErrUnauthorized
		}
		history := src.history
		return zaptx.Slot{Env: env, Peer: peer, Local: slot.Incarnation, Remote: h.DstSlot, Role: zaptx.Source}, history, nil
	})
}

func (src preparedSource) exchange(ctx context.Context, conn zaptx.Peer, waivers map[zapstate.Handoff]bool) error {
	slot, p, h := src.slot, src.plan, src.hello
	abort := func(cause error) error {
		if err := zaptx.Append(slot.Root, h.Tx, zaptx.Record{Phase: "aborting"}); err != nil {
			return errors.Join(cause, err)
		}
		return errors.Join(cause, errAbortPending)
	}
	intent, err := sourceIntent(p)
	if err != nil {
		return abort(err)
	}
	if err := zaptx.Append(slot.Root, h.Tx, zaptx.Record{Phase: "fenced", Intent: intent}); err != nil {
		return err
	}
	if err := zaptx.FenceSource(src.marker, h.Tx, p.Source); err != nil {
		return abort(err)
	}
	var seal sourceSeal
	defer seal.close()
	if err := seal.build(ctx, slot, p, h.Tx, waivers); err != nil {
		if src.pull {
			return abort(namePullHandoff(err))
		}
		return abort(nameWaiver(err))
	}
	begin := zaptx.Begin{Env: h.Env, SrcSlot: h.SrcSlot, DstSlot: h.DstSlot, Role: h.Role, Peer: p.Peer, Epoch: h.Epoch, Predecessor: h.Predecessor, Nonce: h.Nonce}
	prepared, err := seal.prepare(ctx, conn)
	if err != nil {
		// A transport loss can hide a durable prepare. Keep the seal for recovery.
		var refusal *zapwire.Refusal
		if errors.As(err, &refusal) || errors.Is(err, zaptx.ErrConflict) {
			return abort(err)
		}
		return err
	}
	return recordPrepared(ctx, conn, slot.Root, begin, prepared)
}

func (s *sourceSeal) prepare(ctx context.Context, conn zaptx.Peer) (zaptx.Prepared, error) {
	if err := conn.Offer(ctx, s.offer, s.reader()); err != nil {
		return zaptx.Prepared{}, err
	}
	prepared, err := conn.Prepared(ctx)
	if err != nil {
		return zaptx.Prepared{}, err
	}
	if prepared.Tx != s.offer.Tx || prepared.Digest != s.offer.ManifestDigest {
		return zaptx.Prepared{}, zaptx.ErrConflict
	}
	return prepared, nil
}

func recordPrepared(ctx context.Context, conn zaptx.Peer, root string, begin zaptx.Begin, prepared zaptx.Prepared) error {
	if err := zaptx.Append(root, prepared.Tx, zaptx.Record{Phase: "prepared", Digest: prepared.Digest, Nonce: prepared.Nonce}); err != nil {
		return err
	}
	return grantPrepared(ctx, conn, root, begin, prepared)
}

func grantPrepared(ctx context.Context, conn zaptx.Peer, root string, begin zaptx.Begin, prepared zaptx.Prepared) error {
	grant := zaptx.Grant{Tx: prepared.Tx, Epoch: begin.Epoch, GrantHash: zaptx.GrantDigest(prepared.Tx, begin, prepared)}
	// Even an append error can leave a durable grant. Never abort from here.
	if err := zaptx.Append(root, prepared.Tx, zaptx.Record{Phase: "granted", GrantHash: grant.GrantHash}); err != nil {
		return err
	}
	e := zaptx.SourceEvidence{
		View:     zaptx.View{Tx: prepared.Tx},
		Begin:    begin,
		Prepared: prepared,
		Grant:    grant,
	}
	return resumeGrantedSource(ctx, conn, root, e)
}
