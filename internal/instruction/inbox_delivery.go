package instruction

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type DeliveredToArchiveError struct{ MessageID, ArchivePath string }

func (e *DeliveredToArchiveError) Error() string {
	return "message " + e.MessageID + " is in archive " + e.ArchivePath
}

func CheckDelivery(root *fsq.DeliveryRoot, messageID string) error {
	if verifyErr := root.VerifyBase(); verifyErr != nil {
		parent := filepath.Join(filepath.Dir(root.Base()), "meta", "session-archive", filepath.Base(root.Base()))
		entries, _ := os.ReadDir(parent)
		for _, entry := range entries {
			if info, err := entry.Info(); err == nil && os.SameFile(root.FileInfo(), info) {
				return exitcode.WithExitCode(exitcode.ExitActionRequired, &DeliveredToArchiveError{MessageID: messageID, ArchivePath: filepath.Join(parent, entry.Name())})
			}
		}
		return verifyErr
	}
	return nil
}

// auditDelivery reports a committed delivery whose root moved into the
// archive. An error before any commit is returned unchanged.
func auditDelivery(root *fsq.DeliveryRoot, filename string, err error) error {
	var committed *fsq.CommittedDurabilityError
	var partial *fsq.PartialDeliveryError
	if err != nil && !errors.As(err, &committed) && (!errors.As(err, &partial) || len(partial.Delivered) == 0) {
		return err
	}
	if archiveErr := CheckDelivery(root, strings.TrimSuffix(filename, ".md")); archiveErr != nil {
		return archiveErr
	}
	return err
}

// WithOwnerEvidenceReferenceLock serializes a write that can make owner input
// live through a reference. Ordinary messages without evidence refs stay
// lock-free. The plan generation makes an in-flight prune select again.
func WithOwnerEvidenceReferenceLock(root *fsq.DeliveryRoot, refs []string, write func() error) error {
	for _, ref := range refs {
		evidence, err := OwnerEvidenceReference(root, ref)
		if err != nil {
			return err
		}
		if evidence {
			return WithOwnerEvidenceLock(root, write)
		}
	}
	return write()
}

func withOwnerInboxDeliveryLock(root *fsq.DeliveryRoot, recipients []string, data []byte, write func() error) error {
	if !slices.Contains(recipients, thread.HumanHandle) {
		return write()
	}
	header, err := format.ReadHeader(bytes.NewReader(data))
	if err != nil {
		// Preserve the maildir behavior for malformed input. An unreadable
		// header cannot name evidence, and validation remains with the consumer.
		return write()
	}
	return WithOwnerEvidenceReferenceLock(root, header.Refs, write)
}

// DeliverToInbox is fsq.DeliverToInbox plus owner-evidence reference locking.
func DeliverToInbox(root *fsq.DeliveryRoot, agent, filename string, data []byte) (path string, err error) {
	err = withOwnerInboxDeliveryLock(root, []string{agent}, data, func() error {
		path, err = fsq.DeliverToInbox(root, agent, filename, data)
		return err
	})
	return path, auditDelivery(root, filename, err)
}

// DeliverToInboxes is fsq.DeliverToInboxes plus owner-evidence reference locking.
func DeliverToInboxes(root *fsq.DeliveryRoot, recipients []string, filename string, data []byte, authorize ...func() (time.Time, error)) (paths map[string]string, err error) {
	err = withOwnerInboxDeliveryLock(root, recipients, data, func() error {
		if len(authorize) > 0 && authorize[0] != nil {
			if _, err := authorize[0](); err != nil {
				return err
			}
		}
		paths, err = fsq.DeliverToInboxes(root, recipients, filename, data)
		return err
	})
	return paths, auditDelivery(root, filename, err)
}

// DeliverToExistingInbox is fsq.DeliverToExistingInbox plus reference locking.
func DeliverToExistingInbox(root *fsq.DeliveryRoot, agent, filename string, data []byte) (path string, err error) {
	err = withOwnerInboxDeliveryLock(root, []string{agent}, data, func() error {
		path, err = fsq.DeliverToExistingInbox(root, agent, filename, data)
		return err
	})
	return path, auditDelivery(root, filename, err)
}
