package instruction

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// PruneCaptures returns the evidence paths selected by each enabled binding's
// retention policy. With dryRun it only reads a snapshot; otherwise one shared
// owner lock revalidates settings and the complete set before staged removal.
func PruneCaptures(root *fsq.DeliveryRoot, now time.Time, dryRun bool) ([]string, error) {
	return pruneCaptures(root, now, dryRun, nil)
}

// PruneSelectedCaptures revalidates and removes only a caller's approved
// absolute paths. Settings and references are read again under the evidence
// lock; a changed plan, protected record, or replacement file is not removed.
func PruneSelectedCaptures(root *fsq.DeliveryRoot, now time.Time, approved []string) ([]string, error) {
	paths := make(map[string]bool, len(approved))
	for _, path := range approved {
		// pruneEvidence selects root-relative paths; cleanup previews absolute
		// paths rooted at this already pinned delivery capability.
		relative := strings.TrimPrefix(filepath.Clean(path), root.Base()+string(filepath.Separator))
		paths[filepath.Clean(relative)] = true
	}
	return pruneCaptures(root, now, false, paths)
}

const (
	cleanupPruneSlice = StagedCaptureCleanupSlice
	cleanupPruneYield = 20 * time.Millisecond
)

func pruneCaptures(root *fsq.DeliveryRoot, now time.Time, dryRun bool, approved map[string]bool) ([]string, error) {
	return pruneCapturesWithYield(root, now, dryRun, approved, func() { time.Sleep(cleanupPruneYield) })
}

func pruneCapturesWithYield(root *fsq.DeliveryRoot, now time.Time, dryRun bool, approved map[string]bool, yield func()) (selected []string, err error) {
	if dryRun {
		return pruneCapturesUnderCleanupLock(root, now, true, approved, yield)
	}
	err = withOwnerEvidenceCleanupLock(root, func() error {
		selected, err = pruneCapturesUnderCleanupLock(root, now, false, approved, yield)
		return err
	})
	ingestErr := withOwnerEvidenceCaptureLock(root, captureLockWait, func() error { return nil })
	if ingestErr != nil {
		err = errors.Join(err, ingestErr)
	}
	return selected, err
}

func pruneCapturesUnderCleanupLock(root *fsq.DeliveryRoot, now time.Time, dryRun bool, approved map[string]bool, yield func()) ([]string, error) {
	entries, err := root.ReadDir("agents")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	var selected []string
	for _, entry := range entries {
		if !entry.IsDir() || fsq.ValidateHandle(entry.Name()) != nil {
			continue
		}
		seat := entry.Name()
		cfg, err := ReadCaptureConfig(root, seat)
		if err != nil {
			return selected, fmt.Errorf("capture settings for %s: %w", seat, err)
		}
		if !cfg.Enabled && cfg.Harness == "" {
			continue
		}
		sliceStarted := time.Time{}
		paths, err := pruneEvidenceBatch(root, seat, now, "", false, dryRun, approved, 0, func(commit func() error) error {
			if sliceStarted.IsZero() {
				sliceStarted = time.Now()
			}
			err := withOwnerEvidenceReadLock(root, captureLockWait, commit)
			if time.Since(sliceStarted) >= cleanupPruneSlice {
				yield()
				sliceStarted = time.Time{}
			}
			return err
		})
		for _, path := range paths {
			selected = append(selected, filepath.Join(root.Base(), path))
		}
		if err != nil {
			return selected, fmt.Errorf("capture retention for %s: %w", seat, err)
		}
	}
	return selected, nil
}

// CaptureHistoryIDs protects raw evidence and its other retained copies from
// the ordinary history sweeper. An unreadable owner copy protects its filename
// too, and every lifecycle message protects both its filename and its ID.
// The flag never proves authorship; it only prevents an unsafe deletion.
func CaptureHistoryIDs(root *fsq.DeliveryRoot) (map[string]bool, map[string]bool, error) {
	keepIDs, keepFiles := map[string]bool{}, map[string]bool{}
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
		entries, err := root.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || filepath.Ext(name) != ".md" || strings.HasPrefix(name, ".") {
				continue
			}
			fileID := strings.TrimSuffix(name, ".md")
			msg, err := format.ReadMessageFileRoot(root, filepath.Join(dir, name))
			if err != nil {
				keepIDs[fileID], keepFiles[fileID+".md"] = true, true
				continue
			}
			_, flagged := msg.Header.Context[CaptureContext]
			_, lifecycle := msg.Header.Context[LifecycleContext]
			if lifecycle {
				keepFiles[fileID+".md"] = true
				keepIDs[msg.Header.ID] = true
			}
			if msg.Header.From == thread.HumanHandle && flagged {
				keepIDs[fileID], keepIDs[msg.Header.ID] = true, true
			}
		}
	}
	return keepIDs, keepFiles, nil
}
