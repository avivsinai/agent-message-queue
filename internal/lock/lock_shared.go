//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows

package lock

import (
	"fmt"
	"os"
	"time"
)

// lockRetryShared is the pause between non-blocking shared lock attempts.
const lockRetryShared = 20 * time.Millisecond

// WithSharedFileLockUntil is WithSharedFileLock that gives up, without
// running fn, once stopped reports true. A caller whose work can be
// cancelled or can run out of time never waits on the lock past that point.
func WithSharedFileLockUntil(lockPath string, stopped func() bool, fn func() error) error {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open lock file: %w", err)
	}
	defer func() { _ = f.Close() }()
	for {
		ok, err := TryLockShared(f)
		if err != nil {
			return fmt.Errorf("acquire lock: %w", err)
		}
		if ok {
			break
		}
		if stopped() {
			return ErrStopped
		}
		time.Sleep(lockRetryShared)
	}
	defer func() { _ = Unlock(f) }()
	return fn()
}

// WithSharedFileLock runs fn while holding a shared lock on lockPath.
// The lock is released when fn returns.
func WithSharedFileLock(lockPath string, fn func() error) error {
	return WithSharedFileLockUntil(lockPath, func() bool { return false }, fn)
}
