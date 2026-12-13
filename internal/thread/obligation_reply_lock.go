package thread

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// WithObligationReplyLock serializes one request's settlement and answer
// publication. The lock is held across the caller's live-state check and
// publish, so their order decides the obligation's history.
func WithObligationReplyLock(root *fsq.DeliveryRoot, openerID string, fn func() error) error {
	if root == nil || fn == nil {
		return fmt.Errorf("obligation reply lock requires a root and callback")
	}
	if err := fsq.ValidateMessageFilename(openerID + ".md"); err != nil {
		return fmt.Errorf("invalid obligation id %q: %w", openerID, err)
	}
	file, err := root.OpenLockFile("meta", "reply-"+openerID+".lock", 0o600)
	if err != nil {
		return fmt.Errorf("open obligation reply lock: %w", err)
	}
	defer func() { _ = file.Close() }()
	return fsq.WithExclusiveFileLock(file, fn)
}
