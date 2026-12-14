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

// CapturePruneApproval binds one previewed path to its exact verified bytes
// and physical file identity. Confirmation must not turn it back into a
// path-only approval.
type CapturePruneApproval struct {
	Path         string
	RecordID     string
	SHA256       string
	FileIdentity string
}

// PruneCaptures returns the evidence paths selected by each enabled binding's
// retention policy. With dryRun it only reads a snapshot; otherwise one shared
// owner lock revalidates settings and the complete set before staged removal.
func PruneCaptures(root *fsq.DeliveryRoot, now time.Time, dryRun bool) ([]string, error) {
	return pruneCaptures(root, now, dryRun, nil)
}

// PlanCapturePruning returns the path, exact bytes, and physical identity that
// a later confirmed cleanup must match for every member of an approved group.
func PlanCapturePruning(root *fsq.DeliveryRoot, now time.Time) ([]CapturePruneApproval, error) {
	paths, err := PruneCaptures(root, now, true)
	if err != nil {
		return nil, err
	}
	plan := make([]CapturePruneApproval, 0, len(paths))
	for _, path := range paths {
		approval := CapturePruneApproval{Path: path}
		relative := capturePruneRelativePath(root, path)
		err := visitPruneEvidenceFile(root, relative, func(directory *fsq.DeliveryRoot) error {
			name := filepath.Base(relative)
			before, err := directory.Stat(name)
			if err != nil {
				return err
			}
			raw, message, err := format.ReadMessageBytesRoot(root, relative)
			if err != nil {
				return err
			}
			approval.RecordID = message.Header.ID
			after, err := directory.Stat(name)
			if err != nil {
				return err
			}
			if !os.SameFile(before, after) {
				return fmt.Errorf("retention evidence file changed during preview")
			}
			approval.SHA256 = Digest(string(raw))
			approval.FileIdentity, err = fsq.StableFileIdentityInfo(after)
			return err
		})
		if err != nil {
			return nil, err
		}
		plan = append(plan, approval)
	}
	return plan, nil
}

func capturePruneRelativePath(root *fsq.DeliveryRoot, path string) string {
	return filepath.Clean(strings.TrimPrefix(filepath.Clean(path), root.Base()+string(filepath.Separator)))
}

// PruneSelectedCaptures revalidates and removes only a caller's approved
// absolute paths. Settings, references, bytes, and file identities are read
// again under the evidence lock; a changed plan, protected record, changed
// content, or replacement file preserves its whole record group.
func PruneSelectedCaptures(root *fsq.DeliveryRoot, now time.Time, approved []CapturePruneApproval) ([]string, error) {
	paths := make(map[string]CapturePruneApproval, len(approved))
	for _, approval := range approved {
		// pruneEvidence selects root-relative paths; cleanup previews absolute
		// paths rooted at this already pinned delivery capability.
		approval.Path = capturePruneRelativePath(root, approval.Path)
		paths[approval.Path] = approval
	}
	return pruneCaptures(root, now, false, paths)
}

const (
	cleanupPruneSlice = StagedCaptureCleanupSlice
	cleanupPruneYield = 20 * time.Millisecond
)

func pruneCaptures(root *fsq.DeliveryRoot, now time.Time, dryRun bool, approved map[string]CapturePruneApproval) ([]string, error) {
	return pruneCapturesWithYield(root, now, dryRun, approved, func() { time.Sleep(cleanupPruneYield) })
}

func pruneCapturesWithYield(root *fsq.DeliveryRoot, now time.Time, dryRun bool, approved map[string]CapturePruneApproval, yield func()) (selected []string, err error) {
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

func pruneCapturesUnderCleanupLock(root *fsq.DeliveryRoot, now time.Time, dryRun bool, approved map[string]CapturePruneApproval, yield func()) ([]string, error) {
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
		err := withCapturePath(root, false, func(directory *fsq.DeliveryRoot) error {
			entries, err := directory.ReadDir(".")
			if err != nil {
				return err
			}
			results, err := readOwnerHistoryHeaders(directory, dir, entries, time.Time{})
			if err != nil {
				return err
			}
			for _, result := range results {
				name := filepath.Base(result.file.path)
				fileID := strings.TrimSuffix(name, ".md")
				if result.unreadable {
					keepIDs[fileID], keepFiles[name] = true, true
					continue
				}
				if !result.ok {
					continue
				}
				header := result.file.header
				_, flagged := header.Context[CaptureContext]
				_, lifecycle := header.Context[LifecycleContext]
				if lifecycle {
					keepFiles[name] = true
					keepIDs[header.ID] = true
				}
				if header.From == thread.HumanHandle && flagged {
					keepIDs[fileID], keepIDs[header.ID] = true, true
				}
			}
			return nil
		}, strings.Split(dir, string(filepath.Separator))...)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return keepIDs, keepFiles, nil
}
