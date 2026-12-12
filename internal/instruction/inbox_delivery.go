package instruction

import (
	"bytes"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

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
	return path, err
}

// DeliverToInboxes is fsq.DeliverToInboxes plus owner-evidence reference locking.
func DeliverToInboxes(root *fsq.DeliveryRoot, recipients []string, filename string, data []byte) (paths map[string]string, err error) {
	err = withOwnerInboxDeliveryLock(root, recipients, data, func() error {
		paths, err = fsq.DeliverToInboxes(root, recipients, filename, data)
		return err
	})
	return paths, err
}

// DeliverToExistingInbox is fsq.DeliverToExistingInbox plus reference locking.
func DeliverToExistingInbox(root *fsq.DeliveryRoot, agent, filename string, data []byte) (path string, err error) {
	err = withOwnerInboxDeliveryLock(root, []string{agent}, data, func() error {
		path, err = fsq.DeliverToExistingInbox(root, agent, filename, data)
		return err
	})
	return path, err
}

// RetryFromDLQ preserves the original message refs when a retry restores owner
// mail, so it joins the same evidence generation domain as a new delivery.
func RetryFromDLQ(root *fsq.DeliveryRoot, agent, filename string, force bool) error {
	if agent != thread.HumanHandle {
		return fsq.RetryFromDLQ(root, agent, filename, force)
	}
	path, _, err := fsq.FindDLQMessage(root, agent, filename)
	if err != nil {
		return fsq.RetryFromDLQ(root, agent, filename, force)
	}
	_, data, err := fsq.ReadDLQEnvelope(root, path)
	if err != nil {
		return err
	}
	var refs []string
	if header, parseErr := format.ReadHeader(bytes.NewReader(data)); parseErr == nil {
		refs = header.Refs
	}
	return WithOwnerEvidenceReferenceLock(root, refs, func() error {
		return fsq.RetryFromDLQ(root, agent, filename, force)
	})
}
