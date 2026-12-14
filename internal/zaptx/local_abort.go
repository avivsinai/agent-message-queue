package zaptx

import (
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// LocalAbort binds an owner decision to one pre-grant source and its peer.
type LocalAbort struct {
	Tx      string
	Begin   Begin
	Gate    zapgate.Gate
	Control string
}

func localAbort(c *fsq.DeliveryRoot, g zapgate.Gate, s state, idx index) (LocalAbort, error) {
	// A destination cannot activate without a grant. The transition to
	// aborting excludes a concurrent grant under the same control lock.
	open := g.State == zapgate.StateOpen && g.Reason == ""
	fenced := g.State == zapgate.StateClosed && g.Reason == zapgate.ReasonTransferFence && g.Generation == s.generation
	if s.phase != "aborting" || s.begin.Role != Source || idx.pending != s.tx || (!open && !fenced) || s.localView(g).Next != "abort" || s.begin.Epoch != idx.epoch+1 {
		return LocalAbort{}, ErrConflict
	}
	if idx.epoch == 0 && s.begin.Predecessor != strings.Repeat("0", 64) {
		return LocalAbort{}, ErrConflict
	}
	if idx.epoch != 0 && (s.begin.Predecessor != idx.grant || s.begin.Peer != idx.lastPeer || s.begin.DstSlot != idx.lastRemote) {
		return LocalAbort{}, ErrConflict
	}
	return LocalAbort{Tx: s.tx, Begin: s.begin, Gate: g, Control: c.Base()}, nil
}

// InspectLocalAbort reads the evidence before prompting, without holding a
// control lock across terminal input.
func InspectLocalAbort(root, tx string) (LocalAbort, error) {
	if !ValidTx(tx) {
		return LocalAbort{}, ErrConflict
	}
	var evidence LocalAbort
	err := withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, idx, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		evidence, err = localAbort(c, g, s, idx)
		return err
	})
	return evidence, err
}

// SettleLocalAbort records a local decision, never a peer acknowledgement.
func SettleLocalAbort(root string, want LocalAbort) error {
	err := appendStep(root, want.Tx, Record{Phase: "aborted", Reason: "owner settled locally"}, func(c *fsq.DeliveryRoot, s state, g zapgate.Gate, idx index) error {
		current, err := localAbort(c, g, s, idx)
		if err != nil {
			return err
		}
		if current != want {
			return ErrConflict
		}
		return nil
	})
	if err != nil {
		return err
	}
	return FinishSource(root, want.Tx)
}
