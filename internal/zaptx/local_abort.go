package zaptx

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// LocalAbort binds an owner decision to one pre-grant source and its peer.
type LocalAbort struct {
	Tx      string
	Pull    bool // The peer started this transfer.
	Begin   Begin
	Gate    zapgate.Gate
	Control string
}

func localAbort(c *fsq.DeliveryRoot, g zapgate.Gate, s state, idx index) (LocalAbort, error) {
	// A destination cannot activate without a grant. The transition to
	// aborting excludes a concurrent grant under the same control lock.
	open := g.State == zapgate.StateOpen && g.Reason == ""
	fenced := g.State == zapgate.StateClosed && g.Reason == zapgate.ReasonTransferFence && g.Generation == s.generation
	if s.phase != "aborting" || s.begin.Role != Source || idx.pending != s.tx || (!open && !fenced && !s.closingFence(g)) || s.localView(g).Next != "abort" || s.begin.Epoch != idx.epoch+1 {
		return LocalAbort{}, ErrConflict
	}
	if idx.epoch == 0 && s.begin.Predecessor != strings.Repeat("0", 64) {
		return LocalAbort{}, ErrConflict
	}
	if idx.epoch != 0 {
		b := s.begin
		matches := b.Peer == idx.lastPeer && b.DstSlot == idx.lastRemote
		if idx.reclaimed() {
			// The pending begin binds the replacement slot. The retired one cannot return.
			prior := idx.retiredOwners[len(idx.retiredOwners)-1]
			matches = b.Peer == prior.Peer && b.Env == prior.Env && !idx.superseded(b.Env, b.Peer, b.DstSlot, b.Epoch)
		}
		if b.Predecessor != idx.grant || !matches {
			return LocalAbort{}, ErrConflict
		}
	}
	return LocalAbort{Tx: s.tx, Pull: s.records[0].PullHello != "", Begin: s.begin, Gate: g, Control: c.Base()}, nil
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

// admittedEnded finishes the check that a stopped fence left open. A closing
// gate admits nothing new, so a free admission lock stays free.
func admittedEnded(root string) error {
	err := zapgate.ProbeIdle(root)
	var active *zapgate.WritersActiveError
	if errors.As(err, &active) {
		return fmt.Errorf("WRITERS_ACTIVE: an AMQ command still uses %s. When it ends, run this command again", hookfile.ShellQuote(active.Root))
	}
	return err
}

// SettleLocalAbort records a local decision, never a peer acknowledgement.
func SettleLocalAbort(root string, want LocalAbort) error {
	err := appendStep(root, want.Tx, Record{Phase: "aborted", Reason: reasonSettledLocally}, func(c *fsq.DeliveryRoot, s state, g zapgate.Gate, idx index) error {
		current, err := localAbort(c, g, s, idx)
		if err != nil {
			return err
		}
		if current != want {
			return ErrConflict
		}
		if g.State == zapgate.StateClosing {
			return admittedEnded(root)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return FinishSource(root, want.Tx)
}

// unconfirmed reports whether the other computer can still hold this locally
// settled push. A later grant to that computer proves that it ended the push.
func (idx index) unconfirmed(s state) bool {
	return s.settledLocally() && (s.begin.Epoch == idx.epoch+1 || idx.peer != "" && s.begin.Peer != idx.peer)
}

// ConfirmLocalAbort records that the peer ended a push that the owner settled
// here before. The settlement already released the queue, so the record keeps
// the generation of the settlement and has no gate effect.
func ConfirmLocalAbort(root, tx string) error {
	if !ValidTx(tx) {
		return ErrConflict
	}
	return withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, _, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		if s.phase == "aborted" && s.begin.Role == Source && s.records[len(s.records)-1].Reason == ReasonPeerConfirmed {
			return nil // Another recovery recorded it first.
		}
		if !s.settledLocally() {
			return ErrConflict
		}
		r := Record{Phase: "aborted", Reason: ReasonPeerConfirmed, At: time.Now().UTC()}
		if err := s.advance(r); err != nil {
			return err
		}
		raw, err := json.Marshal(entry{Tx: tx, Generation: s.generation, Record: r})
		if err != nil {
			return err
		}
		if _, err := c.AppendLedgerLine("tx", tx+".jsonl", append(raw, '\n')); err != nil {
			return err
		}
		return c.SyncDirChain("tx")
	})
}
