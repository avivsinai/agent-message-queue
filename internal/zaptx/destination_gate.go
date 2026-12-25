package zaptx

import (
	"errors"
	"fmt"
	"os"

	"path/filepath"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func validPrior(g zapgate.Gate) bool {
	return g.Generation < ^uint64(0)-1 && (g.State == zapgate.StateOpen && g.Reason == "" && g.GrantHash == "" ||
		g.State == zapgate.StateClosed && g.Reason == zapgate.ReasonSurrendered)
}

// openDestination reports the open gate that a first import found. Before its
// fence closes, the owner can pause and resume that queue, which only adds
// generations: no other transfer starts while this one is pending.
func (s state) openDestination(g zapgate.Gate) bool {
	prior := *s.prior
	if g.State != zapgate.StateOpen || g.Generation < prior.Generation {
		return false
	}
	prior.Generation = g.Generation
	return prior == g
}

func (s state) destinationGate(g zapgate.Gate) bool {
	prior := *s.prior
	if g == prior || s.openDestination(g) {
		return true
	}
	prior.Generation++
	if prior.State == zapgate.StateOpen && g.Generation > prior.Generation {
		prior.Generation = g.Generation
	}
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

// DestinationOwns reports whether durable destination activation or
// acknowledgement matches this root's open gate. It takes the journal lock
// and never writes. Missing registration is ordinary false; unreadable or
// competing transfer evidence is an error, never proof of a move.
func DestinationOwns(root string) (bool, error) {
	base, err := zapgate.FamilyBase(root)
	if err != nil {
		return false, err
	}
	if base != root {
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			return false, err
		}
		if !zapfence.SessionChildName(filepath.Base(resolved)) {
			return false, errors.New("zap destination root is not a session child")
		}
	}
	_, present, err := zapgate.LoadMarker(base)
	if err != nil || !present {
		return false, err
	}
	owned := false
	err = withControl(base, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		if g.State != zapgate.StateOpen || g.GrantHash == "" {
			return nil
		}
		_, idx, err := scan(c, g, "")
		if err != nil || idx.pending != "" {
			return err
		}
		owned = idx.activeGrant == g.GrantHash && idx.grant == g.GrantHash
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return owned, err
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
			return cleanupActivatedLocked(c, tx, s.begin, idx)
		}
		if s.phase == "aborted" && s.view(g).Next == "none" {
			return removeAbortedOffers(c, tx)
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
			if err := removeAbortedOffers(c, tx); err != nil {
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
	if err := zapgate.ActivateLocked(c, g, grant); err != nil {
		return err
	}
	s, idx, err := scan(c, g, tx)
	if err != nil {
		return fmt.Errorf("environment active; cannot verify private-copy cleanup; rerun recovery: %w", err)
	}
	return cleanupActivatedLocked(c, tx, s.begin, idx)
}

// cleanupActivatedLocked selects only the acknowledged predecessor whose grant
// the return consumed. Missing or replacement lineage retains every seal.
func cleanupActivatedLocked(c *fsq.DeliveryRoot, tx string, b Begin, idx index) error {
	if err := c.SyncRegularNoFollow(filepath.Join("tx", tx+".jsonl")); err != nil {
		return fmt.Errorf("environment active; cannot sync journal before private-copy cleanup; rerun recovery: %w", err)
	}
	if err := c.SyncDirChain("tx"); err != nil {
		return fmt.Errorf("environment active; cannot sync transaction directory before private-copy cleanup; rerun recovery: %w", err)
	}
	if idx.ackedGrant != b.Predecessor {
		idx.ackedSeal = ""
	}
	return removeActivatedCopies(c, tx, idx.ackedSeal)
}

// Activation retires the incoming copy and, on a return, the consumed source seal.
// The newest source seal stays as lineage for a later return.
func removeActivatedCopies(c *fsq.DeliveryRoot, activeTx, predecessorTx string) error {
	if err := c.RemoveAllDirectChild("receive-" + activeTx); err != nil {
		return fmt.Errorf("environment active; cannot remove receive-%s; rerun recovery: %w", activeTx, err)
	}
	if predecessorTx != "" {
		if err := c.RemoveAllDirectChild("seal-" + predecessorTx); err != nil {
			return fmt.Errorf("environment active; cannot remove seal-%s; rerun recovery: %w", predecessorTx, err)
		}
	}
	if err := c.SyncDir("."); err != nil {
		return fmt.Errorf("environment active; cannot sync private-copy removal; rerun recovery: %w", err)
	}
	return nil
}

// Abort discards both complete and interrupted offers for this transaction.
func removeAbortedOffers(c *fsq.DeliveryRoot, tx string) error {
	if err := c.RemoveAllDirectChild("receive-" + tx); err != nil {
		return err
	}
	return removePartialOffers(c, tx)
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
