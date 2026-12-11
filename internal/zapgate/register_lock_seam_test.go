package zapgate

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// TestSlotAddWaitsForRegisterLock: a one-shot write on an unregistered
// root holds LOCK_SH on B/meta/zap-register.lock from its marker check
// to its last durable step. Slot add (LOCK_EX) must wait for that lock.
// The write lands before the marker.
func TestSlotAddWaitsForRegisterLock(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulate a one-shot write on an unregistered root: Guard takes
	// LOCK_SH on the register lock and holds it.
	registerLock := filepath.Join(base, "meta", RegisterLockName)
	f, err := os.OpenFile(registerLock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.LockShared(f); err != nil {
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
		// Good: SlotAdd is waiting for LOCK_EX.
	}

	// Release the register lock (the write's last durable step).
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

	// The marker must exist (the write landed before the marker).
	if _, present, err := LoadMarker(base); err != nil || !present {
		t.Fatalf("marker after SlotAdd: present=%v err=%v", present, err)
	}
}
