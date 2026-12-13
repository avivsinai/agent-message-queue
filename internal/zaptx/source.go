package zaptx

import (
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// NextHistory reads the grant chain from local durable evidence. Start
// must repeat authorization under control.lock before recording a begin.
func NextHistory(root string) (History, error) {
	var h History
	err := withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		_, idx, err := scan(c, g, "")
		if err != nil {
			return err
		}
		if idx.pending != "" {
			return ErrBusy
		}
		h = History{Epoch: idx.epoch, GrantHash: idx.grant}
		if h.Epoch == 0 {
			h.GrantHash = strings.Repeat("0", 64)
		}
		return nil
	})
	return h, err
}

// FenceSource rechecks the durable intent while holding control.lock.
// A delayed caller cannot close a successor's gate after an abort.
func FenceSource(m zapgate.Marker, tx string, expected zapgate.Gate) error {
	if !ValidTx(tx) {
		return ErrConflict
	}
	return withControl(m.RootPath, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, idx, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		if g != expected || g.State != zapgate.StateOpen || idx.pending != tx || s.begin.Role != Source || s.phase != "fenced" || s.generation != g.Generation {
			return ErrConflict
		}
		return zapgate.FenceLocked(m, g)
	})
}

// FinishSource applies only this generation's durable terminal record.
// In particular a lost grant response cannot make the source writable.
func FinishSource(root, tx string) error {
	if !ValidTx(tx) {
		return ErrConflict
	}
	return withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, idx, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		if s.phase == "superseded" {
			return ErrSuperseded
		}
		if s.begin.Role != Source || !s.terminal() {
			return ErrConflict
		}
		if s.view(g).Next == "none" {
			return nil
		}
		if s.generation != g.Generation || g.Generation == ^uint64(0) || idx.pending != tx || g.Reason != zapgate.ReasonTransferFence {
			return ErrConflict
		}
		// A previous append may have lost its final sync. Never reopen
		// admission on the strength of bytes that are merely readable.
		if err := c.SyncRegularNoFollow(filepath.Join("tx", tx+".jsonl")); err != nil {
			return err
		}
		if err := c.SyncDirChain("tx"); err != nil {
			return err
		}
		switch {
		case s.phase == "acked" && g.State == zapgate.StateClosed:
			return zapgate.SetClosedReason(c, g, zapgate.ReasonSurrendered)
		case s.phase == "aborted":
			return zapgate.ReopenFromTransferFence(c, g)
		default:
			return ErrConflict
		}
	})
}
