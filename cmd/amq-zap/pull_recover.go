package main

import (
	"context"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

func sourceHello(e zaptx.SourceEvidence) zaptx.Hello {
	b := e.Begin
	return zaptx.Hello{Proto: zapwire.Protocol, Env: b.Env, Role: zaptx.Source, Tx: e.View.Tx, SrcSlot: b.SrcSlot, DstSlot: b.DstSlot, Epoch: b.Epoch, Predecessor: b.Predecessor, Nonce: b.Nonce, Versions: zapwire.LocalVersions(version)}
}

// Only the original destination has a dial route. Reuse its connection for
// the source's final exchange, without ever rebuilding an offer or grant.
func settlePullSource(ctx context.Context, conn *zapwire.Conn, root string, e zaptx.SourceEvidence) error {
	tx := e.View.Tx
	if e.View.Phase == "granted" || e.View.Phase == "acked" {
		return resumeGrantedSource(ctx, conn, root, e)
	}
	if e.View.Phase != "aborted" {
		if err := zaptx.Append(root, tx, zaptx.Record{Phase: "aborting"}); err != nil {
			return err
		}
	}
	if err := conn.Abort(ctx, tx); err != nil {
		return err
	}
	if e.View.Phase != "aborted" {
		if err := zaptx.Append(root, tx, zaptx.Record{Phase: "aborted", Reason: zaptx.ReasonPeerConfirmed}); err != nil {
			return err
		}
	}
	if err := zaptx.FinishSource(root, tx); err != nil {
		return err
	}
	return conn.ConfirmPullAbort(tx)
}

func recoverPull(ctx context.Context, root, tx string, abortOnly bool) error {
	unlock, err := zaptx.LockPull(root)
	if err != nil {
		return err
	}
	defer unlock()
	g, m, err := zapgate.Status(root)
	if err != nil {
		return err
	}
	slot, err := zapslot.Load(g.Env)
	if err != nil {
		return err
	}
	if root != slot.Root || slot.Incarnation != m.Incarnation || slot.Control != m.Control {
		return zaptx.ErrUnauthorized
	}
	peer, err := xferv3.ParseHost(slot.PeerHostID)
	if err != nil {
		return err
	}
	d := newDestination(ctx, slot)
	defer func() { _ = d.Close() }()
	d.pull = true
	cfg := destinationConfig(d)
	req := zaptx.Pull{Proto: zapwire.Protocol, Env: slot.Env, DstSlot: slot.Incarnation, Versions: cfg.Versions, ResumeTx: tx, AbortOnly: abortOnly}
	view, err := zaptx.Read(root, tx)
	if err == zaptx.ErrUnknown {
		// A lost Hello can leave only the source begin. A surrendered destination
		// can acknowledge an abort of that exact tx, never a grant or offer.
		hist, err := zaptx.Observe(m, g)
		if err != nil || !hist.Surrendered || hist.LastPeer != slot.PeerHostID {
			return zaptx.ErrUnknown
		}
		req.Epoch = hist.Epoch
		req.AbortOnly = true
		cfg.AuthorizeHello = func(_ string, h zaptx.Hello) error {
			if h.SrcSlot != hist.LastRemote || h.Predecessor != hist.GrantHash || h.Nonce == "" {
				return zaptx.ErrUnauthorized
			}
			return d.AuthorizeHello(slot.PeerHostID, h)
		}
	} else {
		if err != nil {
			return err
		}
		if !view.Pull || view.Role != zaptx.Destination || view.Epoch == 0 || abortOnly && (view.Phase == "active" || view.Phase == "granted") {
			return zaptx.ErrConflict
		}
		// A later grant proves the peer settled this transfer. Without
		// that evidence it may still need the final abort or activation ack.
		if !abortOnly && view.Next == "none" && (view.Phase == "aborted" || view.Phase == "active") {
			hist, err := zaptx.Observe(m, g)
			if err != nil {
				return err
			}
			if hist.Epoch > view.Epoch || view.Phase == "aborted" && hist.Epoch == view.Epoch {
				return nil
			}
		}
		req.Epoch = view.Epoch - 1
		cfg.AuthorizeHello = func(peer string, h zaptx.Hello) error {
			_, b, prepared, _, err := zaptx.DestinationEvidence(root, tx)
			if err != nil {
				return err
			}
			if b.Peer != peer || b.Env != h.Env || b.SrcSlot != h.SrcSlot || b.DstSlot != h.DstSlot || b.Nonce != h.Nonce || b.Epoch != h.Epoch || b.Predecessor != h.Predecessor {
				return zaptx.ErrUnauthorized
			}
			d.tx, d.begin, d.prepared = tx, b, prepared
			return nil
		}
	}
	cfg.PreflightOffer = nil
	cfg.Offer = nil
	cfg.Prepared = nil
	if req.AbortOnly {
		cfg.Grant = nil
		cfg.Activated = nil
		cfg.Ack = nil
	}
	return zapwire.DialConfigured(ctx, root, slot.PeerHostID, func(ctx context.Context, p zaptx.Peer) error {
		conn, ok := p.(*zapwire.Conn)
		if !ok {
			return zaptx.ErrUnauthorized
		}
		h, err := conn.Pull(ctx, req)
		if err != nil {
			return err
		}
		if h.Tx != tx || h.Env != slot.Env || h.DstSlot != slot.Incarnation || h.Epoch != req.Epoch+1 {
			return zaptx.ErrUnauthorized
		}
		return conn.ReceivePull(ctx, peer, cfg, h)
	})
}
