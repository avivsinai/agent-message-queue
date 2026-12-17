package instruction

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	capturePruneBudget   = 200 * time.Millisecond
	capturePruneLockWait = 50 * time.Millisecond
)

var errPruneBudgetExceeded = errors.New("capture pruning budget exceeded")

type pruneLockFunc = func(func() error) error

// pruneRecordFailures marks refusals isolated to selected record groups.
// Cleanup can continue with independent seats. Planning and read failures do
// not use this type and still stop the retention run.
type pruneRecordFailures struct{ err error }

func (e *pruneRecordFailures) Error() string { return e.err.Error() }
func (e *pruneRecordFailures) Unwrap() error { return e.err }

// pruneEvidenceBatch scans once and reuses that plan only while no other
// serialized writer ran. Every record is deleted under a fresh lock. A changed
// generation or configuration forces a new plan before deletion.
func pruneEvidenceBatch(root *fsq.DeliveryRoot, seat string, now time.Time, newID string, reserveNew, dryRun bool, approved map[string]CapturePruneApproval, budget time.Duration, lock pruneLockFunc) ([]string, error) {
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
			var pruneErr error
			for _, f := range group {
				pruneErr = errors.Join(pruneErr, f.approvalErr)
			}
			var paths []string
			if pruneErr == nil {
				paths, pruneErr = pruneEvidenceCopies(root, group, false)
				removed = append(removed, paths...)
			}
			if pruneErr != nil {
				failed[id] = true
				retentionLogger.Printf("retention prune of %s failed: %v", id, pruneErr)
				pruneErrors = append(pruneErrors, fmt.Errorf("%s: %w", id, pruneErr))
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

	if len(pruneErrors) > 0 {
		return removed, &pruneRecordFailures{err: errors.Join(pruneErrors...)}
	}
	return removed, nil
}

// RetainedConflictOriginalName returns the original capture filename when name
// identifies a conflict retained by owner-evidence capture or pruning. Repeated
// pruning can append more than one conflict suffix to the same capture.
func RetainedConflictOriginalName(name string) (string, bool) {
	if !strings.HasPrefix(name, pruneStagePrefix) {
		return "", false
	}
	original := strings.TrimPrefix(name, pruneStagePrefix)
	conflicts := 0
	for {
		marker := strings.LastIndex(original, ".conflict-")
		if marker < 0 {
			break
		}
		token := original[marker+len(".conflict-"):]
		if len(token) != 16 || strings.IndexFunc(token, func(r rune) bool {
			return !strings.ContainsRune("0123456789abcdef", r)
		}) >= 0 {
			return "", false
		}
		original = original[:marker]
		conflicts++
	}
	if conflicts == 0 || fsq.ValidateMessageFilename(original) != nil {
		return "", false
	}
	return original, true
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

func visitPruneConflicts(root *fsq.DeliveryRoot, visit func(directory *fsq.DeliveryRoot, name, original string, info os.FileInfo) error) error {
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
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
				if err := visit(directory, entry.Name(), original, info); err != nil {
					return err
				}
			}
			return nil
		}, strings.Split(dir, string(filepath.Separator))...)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func verifyPruneCaptureRecord(root *fsq.DeliveryRoot, msg format.Message, namedID string) (Record, error) {
	if msg.Header.ID != namedID {
		return Record{}, fmt.Errorf("filename and header record IDs differ")
	}
	if msg.Header.From != thread.HumanHandle || msg.Header.FromProject != "" {
		return Record{}, fmt.Errorf("capture record is not from the local owner")
	}
	return terminalCaptureRecord(root, msg)
}

func canonicalPruneCaptureRecord(root *fsq.DeliveryRoot, path string, msg format.Message, namedID string) (Record, error) {
	if filepath.Dir(path) != fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent) {
		return Record{}, fmt.Errorf("capture record is outside owner outbox/sent")
	}
	return verifyPruneCaptureRecord(root, msg, namedID)
}

func selectPruneConflicts(root *fsq.DeliveryRoot, cfg CaptureConfig, now time.Time, removeIDs, protected map[string]bool, verifiedByID map[string]pruneEvidenceFile, newID string, approved map[string]CapturePruneApproval, deadline time.Time) ([]pruneEvidenceFile, error) {
	var selected, readable, unverified []pruneEvidenceFile
	selectedGroups := map[string]bool{}
	approvedGroups := map[string]bool{}
	expiredGroups := map[string]bool{}
	blockedGroups := map[string]bool{}
	for _, approval := range approved {
		if approval.RecordID != "" {
			approvedGroups[approval.RecordID] = true
		}
	}
	err := visitPruneConflicts(root, func(directory *fsq.DeliveryRoot, name, original string, info os.FileInfo) error {
		if !deadline.IsZero() && time.Now().After(deadline) {
			return errPruneBudgetExceeded
		}
		dir, err := filepath.Rel(root.Base(), directory.Base())
		if err != nil {
			return err
		}
		path := filepath.Join(dir, name)
		namedID := strings.TrimSuffix(original, ".md")
		keepUnverified := func(id string, cause error) {
			unverified = append(unverified, pruneEvidenceFile{id: id, path: path,
				verificationErr: fmt.Errorf("retention sibling %s cannot be verified: %w", path, cause)})
		}
		if !info.Mode().IsRegular() {
			keepUnverified(namedID, fmt.Errorf("parked sibling is not a regular file"))
			return nil
		}
		raw, msg, err := format.ReadMessageBytesRoot(root, path)
		if err != nil {
			keepUnverified(namedID, err)
			return nil
		}
		record, err := verifyPruneCaptureRecord(root, msg, namedID)
		if err != nil {
			keepUnverified(namedID, err)
			return nil
		}
		if record.Capture.Source.Seat != cfg.Seat {
			keepUnverified(record.MessageID, fmt.Errorf("parked sibling names capture seat %q", record.Capture.Source.Seat))
			return nil
		}
		if record.MessageID == newID || protected[record.MessageID] {
			blockedGroups[record.MessageID] = true
			return nil
		}
		created, err := time.Parse(time.RFC3339Nano, record.Created)
		if err != nil {
			keepUnverified(record.MessageID, err)
			return nil
		}
		if created.Add(time.Duration(cfg.MaxAgeSeconds) * time.Second).Before(now) {
			expiredGroups[record.MessageID] = true
		}
		expected := pruneEvidenceFile{header: msg.Header, words: msg.Body, raw: raw}
		if verified, ok := verifiedByID[record.MessageID]; ok {
			expected = verified
		} else {
			expected.verificationErr = fmt.Errorf("retention group %s has no verified owner-outbox source for copy %s", record.MessageID, path)
		}
		expected.id, expected.path = record.MessageID, path
		readable = append(readable, expected)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Assemble complete groups before choosing any deletion. One expired or
	// approved member selects every sibling; protected and new records select none.
	for id := range expiredGroups {
		if !blockedGroups[id] {
			removeIDs[id] = true
		}
	}
	for _, f := range readable {
		if !blockedGroups[f.id] && removeIDs[f.id] {
			selected = append(selected, f)
			selectedGroups[f.id] = true
		}
	}
	// Valid approvals carry RecordID, so approvedGroups covers an approved
	// path even when that file is unreadable. Invalid approvals fail separately.
	for _, f := range unverified {
		if !blockedGroups[f.id] && (removeIDs[f.id] || selectedGroups[f.id] || approvedGroups[f.id]) {
			selected = append(selected, f)
		}
	}
	return selected, nil
}
