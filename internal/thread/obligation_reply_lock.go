package thread

import (
	"errors"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const obligationReplyLockWait = 5 * time.Second

// ObligationReplyLockError reports a failure to open or acquire the lock,
// rather than an error returned by its callback.
type ObligationReplyLockError struct{ Err error }

func (e *ObligationReplyLockError) Error() string { return e.Err.Error() }
func (e *ObligationReplyLockError) Unwrap() error { return e.Err }

// ObligationReplyLockTimeoutError reports a bounded lock wait that expired.
type ObligationReplyLockTimeoutError struct{ After time.Duration }

func (e *ObligationReplyLockTimeoutError) Error() string {
	return fmt.Sprintf("timed out after %s waiting for obligation reply lock", e.After)
}
func (e *ObligationReplyLockTimeoutError) Unwrap() error { return lock.ErrStopped }

// WithObligationReplyLock serializes reply settlements and answer publication
// under the root lock with the default bounded wait.
func WithObligationReplyLock(root *fsq.DeliveryRoot, openerID string, fn func() error) error {
	return WithObligationReplyLockWait(root, openerID, obligationReplyLockWait, fn)
}

// WithObligationReplyLockWait holds the root reply lock across the caller's
// live-state check and publish, so their order decides the obligation's
// history. A stuck holder stops the caller after wait.
func WithObligationReplyLockWait(root *fsq.DeliveryRoot, openerID string, wait time.Duration, fn func() error) error {
	if root == nil || fn == nil {
		return fmt.Errorf("obligation reply lock requires a root and callback")
	}
	if err := fsq.ValidateMessageFilename(openerID + ".md"); err != nil {
		return fmt.Errorf("invalid obligation id %q: %w", openerID, err)
	}
	file, err := root.OpenLockFile("meta", "reply.lock", 0o600)
	if err != nil {
		return &ObligationReplyLockError{Err: fmt.Errorf("open obligation reply lock: %w", err)}
	}
	defer func() { _ = file.Close() }()
	deadline := time.Now().Add(wait)
	ran := false
	err = lock.WithExclusiveFileLockUntilFile(file, func() bool { return !time.Now().Before(deadline) }, func() error {
		ran = true
		return fn()
	})
	if err != nil && !ran {
		if errors.Is(err, lock.ErrStopped) {
			return &ObligationReplyLockTimeoutError{After: wait}
		}
		return &ObligationReplyLockError{Err: err}
	}
	return err
}
