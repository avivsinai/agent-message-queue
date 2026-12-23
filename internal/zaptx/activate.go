package zaptx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const planLimit = 16 << 20

// InstallWorktrees applies only the Git worktree portion of a prepared plan.
// zaptx owns queue entries and the journal; workspace owns Git operations.
type InstallWorktrees func(context.Context, []PlanWorktree) error

// ActivationOptions supplies the worktree installer and the recovery boundary.
// AfterOp runs after one entry or worktree operation is durable. An error
// leaves the transaction granted and closed so a later call resumes from disk.
type ActivationOptions struct {
	InstallWorktrees InstallWorktrees
	AfterOp          func(kind string, index int) error
}

// Activate installs or resumes a destination transaction. A terminal active
// record with its original open gate is an exact replay and performs no work.
func Activate(ctx context.Context, root, tx string, options ActivationOptions) error {
	if !ValidTx(tx) {
		return ErrConflict
	}
	return withControl(root, func(c *fsq.DeliveryRoot, g zapgate.Gate) error {
		s, idx, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		grantHash := GrantDigest(tx, s.begin, s.prepared)
		if s.begin.Role != Destination || s.phase != "granted" && s.phase != "active" || s.prior == nil {
			return ErrConflict
		}
		if s.phase == "active" && g.State == zapgate.StateOpen && g.Reason == "" && g.GrantHash == grantHash && idx.grant == grantHash {
			return cleanupActivatedLocked(c, tx, s.begin, idx, true)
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
		if s.phase == "active" {
			if s.generation != g.Generation || idx.epoch != s.begin.Epoch || idx.grant != grantHash || idx.acked {
				return ErrConflict
			}
			return activateDestinationLocked(c, g, tx, grantHash)
		}
		if s.generation != g.Generation || g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonTransferFence {
			return ErrConflict
		}
		plan, err := readPreparedPlan(c, tx, s)
		if err != nil {
			return err
		}
		if err := installEntries(root, tx, plan, options.AfterOp); err != nil {
			return err
		}
		for i, worktree := range plan.Worktrees {
			if options.InstallWorktrees == nil {
				return errors.New("REPAIR_REQUIRED: worktree installer is not configured")
			}
			if err := options.InstallWorktrees(ctx, []PlanWorktree{worktree}); err != nil {
				return fmt.Errorf("REPAIR_REQUIRED: worktree %d %s: %w", i, worktree.Target, err)
			}
			if options.AfterOp != nil {
				if err := options.AfterOp("worktree", i); err != nil {
					return err
				}
			}
		}
		record := Record{Phase: "active", Epoch: s.begin.Epoch, At: time.Now().UTC()}
		if err := appendTransferLocked(c, g, tx, record); err != nil {
			return err
		}
		if options.AfterOp != nil {
			if err := options.AfterOp("journal", 0); err != nil {
				return err
			}
		}
		return activateDestinationLocked(c, g, tx, grantHash)
	})
}

func readPreparedPlan(c *fsq.DeliveryRoot, tx string, s state) (Plan, error) {
	data, err := c.ReadRegularNoFollow(filepath.Join("plans", tx+".json"))
	if err != nil || len(data) > planLimit {
		return Plan{}, errors.New("PLAN_MISMATCH: cannot read prepared plan")
	}
	plan, err := DecodePlan(data)
	if err != nil || plan.Tx != tx || plan.Digest != s.digest || plan.Nonce != s.prepared.Nonce || plan.Epoch != s.begin.Epoch || sha256Hex(data) != s.plan {
		return Plan{}, errors.New("PLAN_MISMATCH: prepared plan does not match journal")
	}
	return plan, nil
}

func appendTransferLocked(c *fsq.DeliveryRoot, g zapgate.Gate, tx string, r Record) error {
	s, idx, err := scan(c, g, tx)
	if err != nil {
		return err
	}
	if idx.pending != "" && idx.pending != tx {
		return ErrBusy
	}
	if err := s.advance(r); err != nil {
		return err
	}
	raw, err := json.Marshal(entry{Tx: tx, Generation: g.Generation, Record: r})
	if err != nil {
		return err
	}
	if _, err := c.AppendLedgerLine("tx", tx+".jsonl", append(raw, '\n')); err != nil {
		return err
	}
	return c.SyncDirChain("tx")
}

func installEntries(root, tx string, plan Plan, after func(string, int) error) error {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	r, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	for i, entry := range plan.Entries {
		if err := installEntry(r, tx, entry); err != nil {
			return fmt.Errorf("REPAIR_REQUIRED: op %d %s: %w", i, entry.Target, err)
		}
		if after != nil {
			if err := after("entry", i); err != nil {
				return err
			}
		}
	}
	// Re-sync even on replay after an interrupted directory creation.
	for _, box := range plan.Mailboxes {
		if err := r.EnsureAgentDirsTransfer(box.Session, box.Agent); err != nil {
			return fmt.Errorf("REPAIR_REQUIRED: mailbox %q in session %q: %w", box.Agent, box.Session, err)
		}
	}
	return nil
}

func installEntry(r *fsq.DeliveryRoot, tx string, entry PlanEntry) error {
	target, stage, displaced, err := entryPaths(tx, entry)
	if err != nil {
		return err
	}
	tuple, err := entryTuple(r, target, stage, displaced, entry)
	if err != nil {
		return err
	}
	switch entry.Op {
	case "keep":
		if tuple == "P--" {
			return nil
		}
	case "place":
		if entry.Prior == planAbsent {
			switch tuple {
			case "-F-":
				return moveEntry(r, stage, target)
			case "F--":
				return syncRenameParents(r, stage, target)
			}
			break
		}
		switch tuple {
		case "PF-":
			if err := moveEntry(r, target, displaced); err != nil {
				return err
			}
			return moveEntry(r, stage, target)
		case "-FP":
			if err := syncRenameParents(r, target, displaced); err != nil {
				return err
			}
			return moveEntry(r, stage, target)
		case "F-P":
			return syncRenameParents(r, stage, target)
		}
	case "delete":
		switch tuple {
		case "P--":
			return moveEntry(r, target, displaced)
		case "--P":
			return syncRenameParents(r, target, displaced)
		}
	}
	return fmt.Errorf("recorded tuple %s is not legal for %s", tuple, entry.Op)
}

func entryPaths(tx string, entry PlanEntry) (string, string, string, error) {
	if !fs.ValidPath(filepath.ToSlash(entry.Target)) || entry.Target == "." || strings.HasPrefix(filepath.ToSlash(entry.Target), "meta/zap/") {
		return "", "", "", errors.New("target is not a portable root entry")
	}
	prefix := filepath.Join("meta", "zap", tx) + string(filepath.Separator)
	check := func(name string) error {
		if name == "" {
			return nil
		}
		_, ok := strings.CutPrefix(name, prefix)
		if !ok || !fs.ValidPath(filepath.ToSlash(name)) {
			return errors.New("transaction staging path escapes its root")
		}
		return nil
	}
	if err := check(entry.Stage); err != nil {
		return "", "", "", err
	}
	if err := check(entry.Displaced); err != nil {
		return "", "", "", err
	}
	return entry.Target, entry.Stage, entry.Displaced, nil
}

func entryTuple(r *fsq.DeliveryRoot, target, stage, displaced string, entry PlanEntry) (string, error) {
	values := make([]byte, 3)
	for i, item := range []struct {
		path  string
		prior string
		final string
	}{{target, entry.Prior, entry.Final}, {stage, planAbsent, entry.Final}, {displaced, entry.Prior, planAbsent}} {
		digest, err := DigestPlanPath(r, item.path)
		if err != nil {
			return "", err
		}
		switch digest {
		case planAbsent:
			values[i] = '-'
		case item.prior:
			values[i] = 'P'
		case item.final:
			values[i] = 'F'
		default:
			return "", fmt.Errorf("path identity differs from plan at %s: got %s prior %s final %s", item.path, digest, item.prior, item.final)
		}
	}
	return string(values), nil
}

func syncRenameParents(r *fsq.DeliveryRoot, from, to string) error {
	if err := r.SyncDir(filepath.Dir(from)); err != nil {
		return err
	}
	return r.SyncDir(filepath.Dir(to))
}

func moveEntry(r *fsq.DeliveryRoot, from, to string) error {
	if err := r.RenameNoReplaceTransfer(from, to); err != nil {
		return err
	}
	if err := r.SyncDir(filepath.Dir(from)); err != nil {
		return err
	}
	return r.SyncDir(filepath.Dir(to))
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
