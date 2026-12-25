package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func sourceIntent(p planReport) (*zaptx.SourceIntent, error) {
	data, err := json.Marshal(p.Scope)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	intent := &zaptx.SourceIntent{Scope: hex.EncodeToString(sum[:])}
	for _, h := range p.Handoffs {
		if h.Waived {
			intent.Waivers = append(intent.Waivers, h)
		}
	}
	return intent, nil
}

func resumePreGrant(ctx context.Context, conn zaptx.Peer, root string, e zaptx.SourceEvidence) error {
	slot, err := zapslot.Load(e.Begin.Env)
	if err != nil {
		return err
	}
	if slot.Root != root || slot.Incarnation != e.Begin.SrcSlot || slot.PeerHostID != e.Begin.Peer || !e.View.CanAbort() {
		return zaptx.ErrConflict
	}
	tx := e.View.Tx
	var seal sourceSeal
	defer seal.close()
	if e.View.Phase == "fenced" {
		if e.Intent == nil {
			return errSourcePreGrantRecovery(root, tx)
		}
		scope, err := loadPlanScope(ctx, slot.Workspace, slot.Env, root)
		if err != nil {
			return err
		}
		p := planReport{Scope: scope, Peer: e.Begin.Peer}
		intent, err := sourceIntent(p)
		if err != nil || intent.Scope != e.Intent.Scope {
			return zaptx.ErrConflict
		}
		waivers := map[zapstate.Handoff]bool{}
		for _, w := range e.Intent.Waivers {
			waivers[zapstate.Handoff{Root: w.Root, Seat: w.Seat}] = true
		}
		g, m, err := zapgate.Status(root)
		if err != nil {
			return err
		}
		if g.State != zapgate.StateClosed {
			if err := zaptx.FenceSource(m, tx, g); err != nil {
				return err
			}
		}
		p.Source.Generation = e.Generation
		if err := seal.build(ctx, slot, p, tx, waivers); err != nil {
			// The fence also refuses most commands that settle this queue.
			return fmt.Errorf("%w\nThe queue stays closed until the transfer ends, so a command named here can refuse. To cancel the transfer first, run amq-zap abort --root %s %s", err, hookfile.ShellQuote(root), tx)
		}
	} else if err := seal.reopen(slot, e); err != nil {
		return err
	}
	if e.View.Phase == "prepared" {
		prepared, err := conn.Prepared(ctx)
		if err != nil {
			return err
		}
		if prepared != e.Prepared {
			return zaptx.ErrConflict
		}
		return grantPrepared(ctx, conn, root, e.Begin, prepared)
	}
	prepared, err := seal.prepare(ctx, conn)
	if err != nil {
		return err
	}
	return recordPrepared(ctx, conn, root, e.Begin, prepared)
}

func (s *sourceSeal) reopen(slot zapslot.Slot, e zaptx.SourceEvidence) error {
	return zapgate.WithTransferFamily(slot.Root, func(_, c *fsq.DeliveryRoot, m zapgate.Marker, g zapgate.Gate) error {
		if m.Incarnation != slot.Incarnation || m.Control != slot.Control {
			return zaptx.ErrConflict
		}
		seal, err := zaptx.ResumeSealLocked(c, g, e)
		if err != nil {
			return err
		}
		dir, err := c.OpenDirectChild("seal-" + seal.Tx)
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		s.offer.Tx, s.offer.ManifestDigest = seal.Tx, seal.Digest
		for i, a := range seal.Artifacts {
			if err := s.add(dir, a); err != nil {
				return err
			}
			if s.offer.Artifacts[i].Size != a.Size || s.offer.Artifacts[i].SHA256 != a.SHA256 {
				return zaptx.ErrConflict
			}
		}
		return nil
	})
}
