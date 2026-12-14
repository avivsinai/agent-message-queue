package zaptx

import (
	"path/filepath"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func validPrior(g zapgate.Gate) bool {
	return g.Generation < ^uint64(0)-1 && (g.State == zapgate.StateOpen && g.Reason == "" && g.GrantHash == "" ||
		g.State == zapgate.StateClosed && g.Reason == zapgate.ReasonSurrendered)
}

func (s state) destinationGate(g zapgate.Gate) bool {
	prior := *s.prior
	if g == prior {
		return true
	}
	prior.Generation++
	prior.Reason = zapgate.ReasonTransferFence
	prior.State = g.State
	return (g.State == zapgate.StateClosing || g.State == zapgate.StateClosed) && prior == g
}

func beginDestination(root string, c *fsq.DeliveryRoot, g zapgate.Gate) error {
	_, m, err := zapgate.Status(root)
	if err != nil {
		return err
	}
	if m.Control != c.Base() || c.VerifyBase() != nil {
		return ErrConflict
	}
	if g.State == zapgate.StateClosed && g.Reason == zapgate.ReasonTransferFence {
		return nil
	}
	return zapgate.BeginDestinationLocked(m, g)
}

// RecoverDestination completes only the gate effect of an existing record.
// It never installs bytes or advances a transaction on the peer's word.
func RecoverDestination(root, tx string) error {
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
		if s.prior == nil {
			return ErrConflict
		}
		grant := GrantDigest(tx, s.begin, s.prepared)
		if s.phase == "active" && g.State == zapgate.StateOpen && g.GrantHash == grant && idx.grant == grant {
			return nil
		}
		if s.phase == "aborted" && s.view(g).Next == "none" {
			return nil
		}
		if idx.pending != tx || !s.destinationGate(g) {
			return ErrConflict
		}
		if err := c.SyncRegularNoFollow(filepath.Join("tx", tx+".jsonl")); err != nil {
			return err
		}
		if err := c.SyncDirChain("tx"); err != nil {
			return err
		}
		switch s.phase {
		case "begin":
			return beginDestination(root, c, g)
		case "aborted":
			if err := removePartialOffers(c, tx); err != nil {
				return err
			}
			if s.prior.State == zapgate.StateClosed {
				return zapgate.RestoreSurrenderedLocked(c, g)
			}
			return zapgate.ReopenFromTransferFence(c, g)
		case "active":
			if s.generation != g.Generation || idx.epoch != s.begin.Epoch || idx.grant != grant || idx.acked {
				return ErrConflict
			}
			return activateDestinationLocked(c, g, tx, grant)
		default:
			return ErrConflict
		}
	})
}

func activateDestinationLocked(c *fsq.DeliveryRoot, g zapgate.Gate, tx, grant string) error {
	if err := removePartialOffers(c, tx); err != nil {
		return err
	}
	return zapgate.ActivateLocked(c, g, grant)
}

// A terminal journal record makes earlier, interrupted offers disposable.
// Sync even on retry after a prior removal whose sync failed.
func removePartialOffers(c *fsq.DeliveryRoot, tx string) error {
	entries, err := c.ReadDir(".")
	if err != nil {
		return err
	}
	prefix := "receive-" + tx + ".partial-"
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), prefix)
		if !ok || !entry.IsDir() {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err != nil || n <= 0 || strconv.Itoa(n) != suffix {
			continue
		}
		if err := c.RemoveAllDirectChild(entry.Name()); err != nil {
			return err
		}
	}
	return c.SyncDir(".")
}
