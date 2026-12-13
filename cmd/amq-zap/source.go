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
	view, err := pushTransfer(context.Background(), env, peer, waivers)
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
	if err := settleReceipts(ctx, slot); err != nil {
		return view, err
	}
	p, err := planTransfer(ctx, env, peer, waivers)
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
		return src.start(ctx, conn, waivers)
	})
	if err != nil {
		return view, fmt.Errorf("transfer %s: %w", h.Tx, err)
	}
	return zaptx.Read(slot.Root, h.Tx)
}

// Both push and pull start the source on the connection that accepted hello.
type preparedSource struct {
	slot    zapslot.Slot
	marker  zapgate.Marker
	plan    planReport
	history zaptx.History
	hello   zaptx.Hello
}

func prepareSource(slot zapslot.Slot, p planReport) (preparedSource, error) {
	var src preparedSource
	g, m, err := zapgate.Status(slot.Root)
	if err != nil || g != p.Source || m.Incarnation != slot.Incarnation || slot.PeerHostID != p.Peer || slot.Control != m.Control {
		return src, zaptx.ErrConflict
	}
	hist, err := zaptx.NextHistory(slot.Root)
	if err != nil {
		return src, err
	}
	if hist.Epoch != p.Destination.Epoch || hist.Epoch == ^uint64(0) {
		return src, zaptx.ErrConflict
	}
	tx, err := zapRandomID()
	if err != nil {
		return src, err
	}
	nonce, err := zapRandomID()
	if err != nil {
		return src, err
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
	return zaptx.Start(slot.Root, peer, remote, func(*fsq.DeliveryRoot) (zaptx.Slot, zaptx.History, error) {
		current, err := zapslot.Load(env)
		if err != nil || current != slot {
			return zaptx.Slot{}, zaptx.History{}, zaptx.ErrUnauthorized
		}
		history := zaptx.History{Epoch: src.history.Epoch, GrantHash: src.history.GrantHash}
		return zaptx.Slot{Env: env, Peer: peer, Local: slot.Incarnation, Remote: h.DstSlot, Role: zaptx.Source}, history, nil
	})
}

func (src preparedSource) start(ctx context.Context, conn zaptx.Peer, waivers map[zapstate.Handoff]bool) error {
	slot, h := src.slot, src.hello
	if err := src.begin(); err != nil {
		return err
	}
	return sourceExchange(ctx, conn, slot, src.marker, src.plan, h, waivers)
}

// A crash hook can interrupt the transaction at a durable boundary.
// An interruption must leave the journal and gate untouched for recovery.
var sourceCrashPoint func(phase string) error

func sourceExchange(ctx context.Context, conn zaptx.Peer, slot zapslot.Slot, m zapgate.Marker, p planReport, h zaptx.Hello, waivers map[zapstate.Handoff]bool) error {
	record := func(r zaptx.Record) error {
		if err := zaptx.Append(slot.Root, h.Tx, r); err != nil {
			return err
		}
		if sourceCrashPoint != nil {
			return sourceCrashPoint(r.Phase)
		}
		return nil
	}
	abort := func(cause error) error {
		if err := record(zaptx.Record{Phase: "aborted", Reason: "prepare failed"}); err != nil {
			return errors.Join(cause, err)
		}
		return errors.Join(cause, abortSource(ctx, slot.Root, h.Tx))
	}
	if err := record(zaptx.Record{Phase: "fenced"}); err != nil {
		return err
	}
	if err := zaptx.FenceSource(m, h.Tx, p.Source); err != nil {
		return abort(err)
	}
	if sourceCrashPoint != nil {
		if err := sourceCrashPoint("fence-closed"); err != nil {
			return err
		}
	}
	var seal sourceSeal
	defer seal.close()
	if err := seal.build(ctx, slot, p, h.Tx, waivers); err != nil {
		return abort(err)
	}
	if err := record(zaptx.Record{Phase: "sealed", Digest: seal.offer.ManifestDigest}); err != nil {
		return err
	}
	if err := conn.Offer(ctx, seal.offer, seal.reader()); err != nil {
		return abort(err)
	}
	prepared, err := conn.Prepared(ctx)
	if err != nil {
		return abort(err)
	}
	if prepared.Tx != h.Tx || prepared.Digest != seal.offer.ManifestDigest {
		return abort(zaptx.ErrConflict)
	}
	if err := record(zaptx.Record{Phase: "prepared", Digest: prepared.Digest, Nonce: prepared.Nonce}); err != nil {
		return err
	}
	begin := zaptx.Begin{Env: h.Env, SrcSlot: h.SrcSlot, DstSlot: h.DstSlot, Role: h.Role, Peer: p.Peer, Epoch: h.Epoch, Predecessor: h.Predecessor, Nonce: h.Nonce}
	grant := zaptx.Grant{Tx: h.Tx, Epoch: h.Epoch, GrantHash: zaptx.GrantDigest(h.Tx, begin, prepared)}
	// Even an append error can leave a durable grant. Never abort from here.
	if err := record(zaptx.Record{Phase: "granted", GrantHash: grant.GrantHash}); err != nil {
		return err
	}
	e := zaptx.SourceEvidence{
		View:     zaptx.View{Tx: h.Tx},
		Begin:    begin,
		Prepared: prepared,
		Grant:    grant,
	}
	return resumeGrantedSource(ctx, conn, slot.Root, e)
}
