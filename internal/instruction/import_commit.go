package instruction

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// ImportObservedMaxima reserves numbering past every source ID, including
// source-only records that receive no alias.
func ImportObservedMaxima(plan ImportPlan) map[displayid.Kind]uint64 {
	maxima := map[displayid.Kind]uint64{}
	for _, planned := range plan.Records {
		number, err := importRecordNumber(planned.record)
		if err != nil {
			continue
		}
		kind := displayid.KindOwnerRecord
		if planned.record.Kind == ImportKindStandingOrder {
			kind = displayid.KindStandingOrder
		}
		if number > maxima[kind] {
			maxima[kind] = number
		}
	}
	return maxima
}

// ImportAssignments returns the aliases for every record in the bundle,
// including records already committed by an earlier partial run.
func ImportAssignments(plan ImportPlan) ([]displayid.Assignment, error) {
	assignments := make([]displayid.Assignment, 0, len(plan.Records))
	for _, record := range plan.Records {
		if record.record.Kind == ImportKindStandingOrder {
			if record.Disposition == "source_only" {
				continue
			}
			number, err := importRecordNumber(record.record)
			if err != nil {
				return nil, err
			}
			assignments = append(assignments, displayid.Assignment{
				Kind: displayid.KindStandingOrder, Number: number,
				Target: displayid.Target{Root: "base", ID: record.message.Header.ID},
			})
			continue
		}
		entry := thread.EntryFromHeader(record.message.Header)
		entry.Body = record.message.Body
		evidence, err := decodeImportEvidence(entry)
		if err != nil {
			return nil, err
		}
		if evidence == nil {
			return nil, fmt.Errorf("%w: import plan record has no owner_import evidence", ErrInvalidProof)
		}
		number, err := importOwnerNumber(evidence.Record)
		if err != nil {
			return nil, err
		}
		assignments = append(assignments, displayid.Assignment{
			Kind: displayid.KindOwnerRecord, Number: number,
			Target: displayid.Target{Root: "base", ID: record.message.Header.ID},
		})
	}
	return assignments, nil
}

// CommitImport writes immutable owner-outbox status and decision records.
// Owner-record batches are checked under the lock before the first write.
// Standing-order checks interleave with their writes. A replay never replaces
// a file; an identical race winner is equivalent to a skip.
func CommitImport(root *fsq.DeliveryRoot, plan ImportPlan) error {
	if err := root.EnsureAgentDirsSynced(thread.HumanHandle); err != nil {
		return err
	}
	return withOwnerEvidenceImportLock(root, func() error {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
		suffixes := make(map[string]string, len(plan.Records))
		recordSuffixes := make([]string, len(plan.Records))
		for index, record := range plan.Records {
			if record.record.Kind == ImportKindStandingOrder {
				continue
			}
			entry := thread.EntryFromHeader(record.message.Header)
			entry.Body = record.message.Body
			evidence, err := decodeImportEvidence(entry)
			if err != nil {
				return err
			}
			if evidence == nil {
				return fmt.Errorf("%w: import plan record has no owner_import evidence", ErrInvalidProof)
			}
			suffix := importSuffix(evidence.Source, evidence.Record, evidence.Role) + ".md"
			if previous, exists := suffixes[suffix]; exists && previous != evidence.Record.LegacyID {
				return fmt.Errorf("%w: %s and %s share one identity", ErrImportConflict, previous, evidence.Record.LegacyID)
			}
			suffixes[suffix] = evidence.Record.LegacyID
			recordSuffixes[index] = suffix
		}
		entries, err := root.ReadDir(dir)
		if err != nil {
			return err
		}
		matches := make(map[string][]format.Message, len(suffixes))
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			marker := strings.LastIndex(entry.Name(), "_import_")
			if marker < 0 {
				continue
			}
			suffix := entry.Name()[marker:]
			if _, wanted := suffixes[suffix]; !wanted {
				continue
			}
			message, err := format.ReadMessageFileRoot(root, dir+"/"+entry.Name())
			if err != nil {
				return err
			}
			matches[suffix] = append(matches[suffix], message)
		}

		writes := make([]bool, len(plan.Records))
		for index, record := range plan.Records {
			if record.record.Kind == ImportKindStandingOrder {
				continue
			}
			suffix := recordSuffixes[index]
			stored := matches[suffix]
			if len(stored) > 1 {
				return fmt.Errorf("%w: multiple messages share %s", ErrImportConflict, suffix)
			}
			if len(stored) == 1 {
				if !sameImportFacts(stored[0], record.message) {
					return fmt.Errorf("%w: %s changed during import", ErrImportConflict, suffixes[suffix])
				}
				continue
			}
			writes[index] = record.Write
		}
		for index, record := range plan.Records {
			if record.record.Kind == ImportKindStandingOrder {
				continue
			}
			if !writes[index] {
				continue
			}
			if err := root.WriteFileWholeExclusive(dir, record.message.Header.ID+".md", record.data, 0o600); err != nil {
				if !errors.Is(err, os.ErrExist) {
					return fmt.Errorf("commit imported owner record %s: %w", record.message.Header.ID, err)
				}
				stored, readErr := format.ReadMessageFileRoot(root, filepath.Join(dir, record.message.Header.ID+".md"))
				if readErr != nil {
					return readErr
				}
				if !sameImportFacts(stored, record.message) {
					return fmt.Errorf("%w: %s changed during import", ErrImportConflict, record.message.Header.ID)
				}
			}
		}
		return commitStandingOrderImport(root, plan)
	})
}
