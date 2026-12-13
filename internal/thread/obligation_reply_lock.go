package thread

import (
	"errors"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const obligationReplyLockWait = 5 * time.Second

// WithObligationReplyLock serializes one request's settlement and answer
// publication. The lock is held across the caller's live-state check and
// publish, so their order decides the obligation's history. A stuck holder
// stops the caller after a bounded wait.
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
	deadline := time.Now().Add(obligationReplyLockWait)
	err = lock.WithExclusiveFileLockUntilFile(file, func() bool { return !time.Now().Before(deadline) }, fn)
	if errors.Is(err, lock.ErrStopped) {
		return fmt.Errorf("timed out after %s waiting for obligation reply lock", obligationReplyLockWait)
	}
	return err
}
