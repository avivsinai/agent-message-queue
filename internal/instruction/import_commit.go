package instruction

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// CommitImport writes only immutable owner-outbox status records. A replay
// never replaces a file; an identical race winner is equivalent to a skip.
func CommitImport(root *fsq.DeliveryRoot, plan ImportPlan) error {
	if err := root.EnsureAgentDirsSynced(thread.HumanHandle); err != nil {
		return err
	}
	return withOwnerEvidenceImportLock(root, func() error {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
		for _, record := range plan.records {
			if !record.write {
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
			stored, found, err := readImportBySuffix(root, evidence.Source, evidence.Record, evidence.Role)
			if err != nil {
				return err
			}
			if found {
				if !sameImportFacts(stored, record.message) {
					return fmt.Errorf("%w: %s changed during import", ErrImportConflict, evidence.Record.LegacyID)
				}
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
