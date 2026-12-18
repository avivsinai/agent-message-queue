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

// ImportAssignments returns the aliases for every record in the bundle,
// including records already committed by an earlier partial run.
func ImportAssignments(plan ImportPlan) ([]displayid.Assignment, error) {
	assignments := make([]displayid.Assignment, 0, len(plan.records))
	for _, record := range plan.records {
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

// CommitImport writes only immutable owner-outbox status records. The whole
// batch is checked under the lock before the first write. A replay never
// replaces a file; an identical race winner is equivalent to a skip.
func CommitImport(root *fsq.DeliveryRoot, plan ImportPlan) error {
	if err := root.EnsureAgentDirsSynced(thread.HumanHandle); err != nil {
		return err
	}
	return withOwnerEvidenceImportLock(root, func() error {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
		suffixes := make(map[string]string, len(plan.records))
		recordSuffixes := make([]string, len(plan.records))
		for index, record := range plan.records {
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

		writes := make([]bool, len(plan.records))
		for index, record := range plan.records {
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
			writes[index] = record.write
		}
		for index, record := range plan.records {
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
		return nil
	})
}
