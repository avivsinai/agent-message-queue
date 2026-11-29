//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package lock

import "os"

// LockShared returns ErrUnsupported: this platform has no interprocess
// file lock.
func LockShared(*os.File) error { return ErrUnsupported }

// TryLockShared returns ErrUnsupported: this platform has no interprocess
// file lock.
func TryLockShared(*os.File) (bool, error) { return false, ErrUnsupported }
