package zapgate

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// TestSlotAddWaitsForRegisterLock: a one-shot write holding the register
// lock at the named seam makes slot add wait, and the write lands before
// the marker.
func TestSlotAddWaitsForRegisterLock(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Hold the register lock (the seam a one-shot write holds).
	registerLock := filepath.Join(base, "meta", RegisterLockName)
	f, err := os.OpenFile(registerLock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Lock(f); err != nil {
		t.Fatal(err)
	}

	// Start SlotAdd in a goroutine; it must wait for the register lock.
	done := make(chan error, 1)
	go func() {
		done <- SlotAdd(base, control, "env-1", "inc-1")
	}()

	// Verify SlotAdd has not completed within a short window.
	select {
	case err := <-done:
		t.Fatalf("SlotAdd completed while register lock held: %v", err)
	case <-time.After(100 * time.Millisecond):
		// Good: SlotAdd is waiting.
	}

	// Release the register lock.
	if err := lock.Unlock(f); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	// SlotAdd must now complete.
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SlotAdd after register lock release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SlotAdd did not complete after register lock release")
	}

	// The marker must exist.
	if _, present, err := LoadMarker(base); err != nil || !present {
		t.Fatalf("marker after SlotAdd: present=%v err=%v", present, err)
	}
}
