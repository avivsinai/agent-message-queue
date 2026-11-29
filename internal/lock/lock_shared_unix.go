//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package lock

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// LockShared takes a shared flock on f, waiting until no exclusive holder
// remains. The lock belongs to the open file description: another open of
// the same file, in this process or another, holds its own.
func LockShared(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_SH)
}

// TryLockShared takes the lock of LockShared without waiting. ok is false,
// with no error, when an exclusive holder has it.
func TryLockShared(f *os.File) (ok bool, err error) {
	err = unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	return false, err
}
