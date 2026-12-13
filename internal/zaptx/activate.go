package zaptx

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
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
		s, _, err := scan(c, g, tx)
		if err != nil {
			return err
		}
		if s.begin.Role != Destination || s.phase != "granted" && s.phase != "active" {
			return ErrConflict
		}
		grantHash := GrantDigest(tx, s.begin, s.prepared)
		if g.State == zapgate.StateOpen && g.Reason == "" {
			if s.phase == "active" && g.GrantHash == grantHash && g.Generation > s.generation {
				return nil
			}
			return ErrConflict
		}
		if g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonTransferFence {
			return ErrConflict
		}
		if s.phase == "active" {
			return zapgate.ActivateLocked(c, g, grantHash)
		}
		plan, err := readPreparedPlan(c, tx, s)
		if err != nil {
			return err
		}
		if err := installEntries(root, tx, plan.Entries, options.AfterOp); err != nil {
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
		if err := appendActiveLocked(c, g, tx, record); err != nil {
			return err
		}
		if options.AfterOp != nil {
			if err := options.AfterOp("journal", 0); err != nil {
				return err
			}
		}
		return zapgate.ActivateLocked(c, g, grantHash)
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

func appendActiveLocked(c *fsq.DeliveryRoot, g zapgate.Gate, tx string, r Record) error {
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

func installEntries(root, tx string, entries []PlanEntry, after func(string, int) error) error {
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	r, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	for i, entry := range entries {
		if err := installEntry(r, tx, entry); err != nil {
			return fmt.Errorf("REPAIR_REQUIRED: op %d %s: %w", i, entry.Target, err)
		}
		if after != nil {
			if err := after("entry", i); err != nil {
				return err
			}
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

// DigestPlanPath hashes one portable root entry through the pinned delivery root.
// Prepare and activation use this same algorithm for prior and final identities.
func DigestPlanPath(r *fsq.DeliveryRoot, name string) (string, error) {
	if name == "" {
		return planAbsent, nil
	}
	info, err := r.Lstat(name)
	if os.IsNotExist(err) {
		return planAbsent, nil
	}
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if err := digestPlanNode(r, name, "", info, h); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func digestPlanNode(r *fsq.DeliveryRoot, name, relative string, info os.FileInfo, h io.Writer) error {
	var kind byte
	switch {
	case info.IsDir():
		kind = 1
	case info.Mode().IsRegular():
		kind = 2
	default:
		return errors.New("portable entry contains a non-regular file")
	}
	if err := binary.Write(h, binary.BigEndian, uint32(len(relative))); err != nil {
		return err
	}
	if _, err := io.WriteString(h, relative); err != nil {
		return err
	}
	if _, err := h.Write([]byte{kind}); err != nil {
		return err
	}
	if err := binary.Write(h, binary.BigEndian, uint32(info.Mode().Perm())); err != nil {
		return err
	}
	if kind == 2 {
		file, _, err := r.OpenRegularNoFollow(name)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		if err := binary.Write(h, binary.BigEndian, uint64(info.Size())); err != nil {
			return err
		}
		if _, err := io.Copy(h, file); err != nil {
			return err
		}
		return nil
	}
	children, err := r.ReadDir(name)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(children))
	for _, child := range children {
		names = append(names, child.Name())
	}
	sort.Strings(names)
	for _, child := range names {
		childName := filepath.Join(name, child)
		childRelative := child
		if relative != "" {
			childRelative = relative + "/" + child
		}
		info, err := r.Lstat(childName)
		if err != nil {
			return err
		}
		if err := digestPlanNode(r, childName, childRelative, info, h); err != nil {
			return err
		}
	}
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
