package instruction

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	capturePruneBudget   = 200 * time.Millisecond
	capturePruneLockWait = 50 * time.Millisecond
)

var errPruneBudgetExceeded = errors.New("capture pruning budget exceeded")

type pruneLockFunc = func(func() error) error

// pruneEvidenceBatch scans once and reuses that plan only while no other
// serialized writer ran. Every record is deleted under a fresh lock. A changed
// generation or configuration forces a new plan before deletion.
func pruneEvidenceBatch(root *fsq.DeliveryRoot, seat string, now time.Time, newID string, reserveNew, dryRun bool, approved map[string]bool, budget time.Duration, lock pruneLockFunc) ([]string, error) {
	if dryRun {
		cfg, err := ReadCaptureConfig(root, seat)
		if err != nil {
			return nil, err
		}
		selected, err := pruneEvidencePlan(root, cfg, now, newID, reserveNew, true, approved, time.Time{})
		if err != nil {
			return nil, err
		}
		return pruneEvidenceCopies(root, selected, true)
	}

	started := time.Now()
	deadline := time.Time{}
	if budget > 0 {
		deadline = started.Add(budget)
	}
	var removed []string
	var pending []pruneEvidenceFile
	var plannedCfg CaptureConfig
	var plannedGeneration uint64
	failed := map[string]bool{}
	var pruneErrors []error
	first := true
	for first || len(pending) > 0 {
		if !first && budget > 0 && time.Since(started) >= budget {
			break
		}
		first = false
		err := lock(func() error {
			cfg, err := ReadCaptureConfig(root, seat)
			if err != nil {
				return err
			}
			if !cfg.Enabled && cfg.Harness == "" {
				pending = nil
				return nil
			}
			generation, err := ownerEvidencePlanGeneration(root)
			if err != nil {
				return err
			}
			matches := pending != nil && cfg == plannedCfg && generation == plannedGeneration
			if pending == nil || cfg != plannedCfg || !matches {
				// SHORTCUT: a reference-capable write replans the whole mailbox, so
				// writes every 150 ms can starve cleanup. Upgrade: invalidate only
				// the records each write can reference.
				selected, err := pruneEvidencePlan(root, cfg, now, newID, reserveNew, false, approved, deadline)
				if err != nil {
					return err
				}
				pending = make([]pruneEvidenceFile, 0, len(selected))
				for _, f := range selected {
					if !failed[f.id] {
						pending = append(pending, f)
					}
				}
				plannedCfg = cfg
				plannedGeneration = generation
			}
			if len(pending) == 0 {
				return nil
			}
			id := pending[0].id
			group := make([]pruneEvidenceFile, 0, 3)
			remaining := make([]pruneEvidenceFile, 0, len(pending))
			for _, f := range pending {
				if f.id == id {
					group = append(group, f)
				} else {
					remaining = append(remaining, f)
				}
			}
			pending = remaining
			paths, pruneErr := pruneEvidenceCopies(root, group, false)
			removed = append(removed, paths...)
			if pruneErr != nil {
				failed[id] = true
				retentionLogger.Printf("retention prune of %s failed: %v", id, pruneErr)
				pruneErrors = append(pruneErrors, fmt.Errorf("%s: %w", id, pruneErr))
			} else if len(paths) == len(group) {
				conflicts, err := pruneRecordConflicts(root, id)
				removed = append(removed, conflicts...)
				if err != nil {
					pruneErrors = append(pruneErrors, err)
				}
			}
			plannedGeneration, err = ownerEvidencePlanGeneration(root)
			return err
		})
		if errors.Is(err, errPruneBudgetExceeded) {
			return removed, nil
		}
		if err != nil {
			return removed, err
		}
	}

	for budget == 0 || time.Since(started) < budget {
		progressed := false
		err := lock(func() error {
			cfg, err := ReadCaptureConfig(root, seat)
			if err != nil {
				return err
			}
			path, found, err := pruneOneExpiredConflict(root, now, cfg.MaxAgeSeconds)
			if err != nil {
				return err
			}
			if found {
				removed = append(removed, path)
				progressed = true
			}
			return nil
		})
		if err != nil {
			return removed, err
		}
		if !progressed {
			break
		}
	}
	return removed, errors.Join(pruneErrors...)
}

func pruneConflictOriginalName(name string) (string, bool) {
	if !strings.HasPrefix(name, pruneStagePrefix) {
		return "", false
	}
	rest := strings.TrimPrefix(name, pruneStagePrefix)
	marker := strings.LastIndex(rest, ".conflict-")
	if marker < 0 || len(rest)-marker-len(".conflict-") != 16 {
		return "", false
	}
	for _, r := range rest[marker+len(".conflict-"):] {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return "", false
		}
	}
	original := rest[:marker]
	if _, ok := pruneOriginalName(pruneStageName(original)); !ok {
		return "", false
	}
	return original, true
}

func visitPruneConflicts(root *fsq.DeliveryRoot, visit func(directory *fsq.DeliveryRoot, name, original string, info os.FileInfo) (bool, error)) (string, bool, error) {
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
		var removed string
		found := false
		err := withCapturePath(root, false, func(directory *fsq.DeliveryRoot) error {
			entries, err := directory.ReadDir(".")
			if err != nil {
				return err
			}
			for _, entry := range entries {
				original, ok := pruneConflictOriginalName(entry.Name())
				if !ok {
					continue
				}
				info, err := directory.Lstat(entry.Name())
				if err != nil {
					return err
				}
				if !info.Mode().IsRegular() {
					continue
				}
				done, err := visit(directory, entry.Name(), original, info)
				if err != nil {
					return err
				}
				if done {
					removed = filepath.Join(dir, entry.Name())
					found = true
					return nil
				}
			}
			return nil
		}, strings.Split(dir, string(filepath.Separator))...)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || found {
			return removed, found, err
		}
	}
	return "", false, nil
}

func pruneRecordConflicts(root *fsq.DeliveryRoot, id string) ([]string, error) {
	var removed []string
	for {
		path, found, err := visitPruneConflicts(root, func(directory *fsq.DeliveryRoot, name, original string, _ os.FileInfo) (bool, error) {
			if original != id+".md" {
				return false, nil
			}
			if err := advanceOwnerEvidenceGeneration(root); err != nil {
				return false, err
			}
			if err := directory.Remove(name); err != nil {
				return false, err
			}
			retentionLogger.Printf("retention pruned conflict %s", filepath.Join(directory.Base(), name))
			return true, nil
		})
		if err != nil {
			return removed, err
		}
		if !found {
			return removed, nil
		}
		removed = append(removed, path)
	}
}

func pruneOneExpiredConflict(root *fsq.DeliveryRoot, now time.Time, maxAgeSeconds int64) (string, bool, error) {
	return visitPruneConflicts(root, func(directory *fsq.DeliveryRoot, name, _ string, info os.FileInfo) (bool, error) {
		if !info.ModTime().Add(time.Duration(maxAgeSeconds) * time.Second).Before(now) {
			return false, nil
		}
		if err := advanceOwnerEvidenceGeneration(root); err != nil {
			return false, err
		}
		if err := directory.Remove(name); err != nil {
			return false, err
		}
		retentionLogger.Printf("retention pruned expired conflict %s", filepath.Join(directory.Base(), name))
		return true, nil
	})
}
