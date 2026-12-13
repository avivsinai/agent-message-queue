package zaptx

import (
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// FinishDestination applies only this generation's durable terminal record to
// the destination gate. A lost active response cannot reopen admission on the
// strength of bytes that are merely readable: the active record must be durable
// before the destination reopens with the new generation.
func FinishDestination(root, tx string) error {
	if !ValidTx(tx) {
		return ErrConflict
	}
	return withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, idx, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		if s.begin.Role != Destination || !s.terminal() {
			return ErrConflict
		}
		if s.generation != g.Generation || g.Generation == ^uint64(0) || idx.pending != tx || g.Reason != zapgate.ReasonTransferFence {
			return ErrConflict
		}
		// Re-sync so a lost final sync cannot make a half-durable record
		// reopen the destination.
		if err := c.SyncRegularNoFollow(filepath.Join("tx", tx+".jsonl")); err != nil {
			return err
		}
		if err := c.SyncDirChain("tx"); err != nil {
			return err
		}
		switch {
		case s.phase == "active" && (g.State == zapgate.StateClosing || g.State == zapgate.StateClosed):
			// The one-way door is the durable active record plus the staged
			// install the handler performed before recording it. Reopening
			// admits the new generation.
			return zapgate.ReopenFromTransferFence(c, g)
		case s.phase == "aborted" && (g.State == zapgate.StateClosing || g.State == zapgate.StateClosed):
			// An abort before grant returns the destination to its prior
			// owner state without installing anything.
			return zapgate.ReopenFromTransferFence(c, g)
		default:
			return ErrConflict
		}
	})
}
