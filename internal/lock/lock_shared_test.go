//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows

package lock

import (
	"path/filepath"
	"testing"
	"time"
)

// A shared holder excludes an exclusive taker and vice versa; two shared
// holders overlap; releasing one shared holder frees the waiter.
func TestSharedLockExcludesExclusiveAndOverlapsShared(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "resource.lock")

	sharedEntered := make(chan struct{})
	sharedRelease := make(chan struct{})
	sharedDone := make(chan error, 1)
	go func() {
		sharedDone <- WithSharedFileLock(lockPath, func() error {
			close(sharedEntered)
			<-sharedRelease
			return nil
		})
	}()
	select {
	case <-sharedEntered:
	case err := <-sharedDone:
		t.Fatalf("shared holder did not enter: %v", err)
	case <-time.After(time.Second):
		t.Fatal("shared holder did not enter within timeout")
	}

	release, ok, err := TryExclusive(lockPath)
	if err != nil || ok {
		if ok {
			release()
		}
		t.Fatalf("TryExclusive under a shared lock = (%v, %v), want busy", ok, err)
	}

	secondEntered := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- WithSharedFileLock(lockPath, func() error {
			close(secondEntered)
			return nil
		})
	}()
	select {
	case <-secondEntered:
	case <-time.After(time.Second):
		t.Fatal("second shared holder did not enter while the first held")
	}

	close(sharedRelease)
	if err := <-sharedDone; err != nil {
		t.Fatalf("first shared lock: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second shared lock: %v", err)
	}

	exclusiveEntered := make(chan struct{})
	exclusiveDone := make(chan error, 1)
	go func() {
		exclusiveDone <- WithExclusiveFileLock(lockPath, func() error {
			close(exclusiveEntered)
			return nil
		})
	}()
	select {
	case <-exclusiveEntered:
	case <-time.After(time.Second):
		t.Fatal("exclusive holder did not enter after shared holders released")
	}
	if err := <-exclusiveDone; err != nil {
		t.Fatalf("exclusive lock: %v", err)
	}
}
