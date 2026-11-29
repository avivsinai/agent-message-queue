//go:build windows

package lock

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// LockShared takes a shared LockFileEx lock on f, waiting until no exclusive
// holder remains. The lock belongs to the handle: another open of the same
// file, in this process or another, holds its own. Every holder locks the
// same one byte at offset 0, so a shared lock excludes every exclusive lock
// on that byte and an exclusive lock excludes every shared one.
func LockShared(f *os.File) error {
	var overlapped windows.Overlapped
	return windows.LockFileEx(windows.Handle(f.Fd()), 0, 0, 1, 0, &overlapped)
}

// TryLockShared takes the lock of LockShared without waiting. ok is false,
// with no error, when an exclusive holder has it.
func TryLockShared(f *os.File) (ok bool, err error) {
	var overlapped windows.Overlapped
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return false, err
}
