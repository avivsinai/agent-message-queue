package instruction

import (
	"errors"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// CaptureThread names the owner-evidence thread shared by linked records.
// It does not imply classification, approval, or permission to execute.
const CaptureThread = "owner-instructions"

// WithOwnerEvidenceLock serializes commits that can create or destroy owner
// evidence. Lifecycle references protecting raw evidence must be committed
// under this same lock. It grants no capture, promotion, or execution authority.
// Lock acquisition has a bounded wait; the callback runs only after acquisition.
func WithOwnerEvidenceLock(root *fsq.DeliveryRoot, commit func() error) error {
	return withOwnerEvidenceLock(root, 750*time.Millisecond, commit)
}

func withOwnerEvidenceLock(root *fsq.DeliveryRoot, wait time.Duration, commit func() error) error {
	if err := root.EnsureAgentDirsSynced(thread.HumanHandle); err != nil {
		return err
	}
	f, err := root.OpenLockFile("agents/"+thread.HumanHandle, ".instruction-capture.lock", 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	deadline := time.Now().Add(wait)
	for {
		locked, err := lock.TryLock(f)
		if err != nil {
			return err
		}
		if locked {
			break
		}
		if !time.Now().Before(deadline) {
			return errors.New("owner-evidence lock is busy")
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer func() { _ = lock.Unlock(f) }()
	return commit()
}
