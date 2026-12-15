//go:build unix

package fsq

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMoveToDLQHoldsRegisterFence(t *testing.T) {
	root := t.TempDir()
	if err := EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := EnsureAgentDirs(root, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(AgentInboxNew(root, "alice"), "bad.md"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(root, "meta", "zap-register.lock")
	held := false
	old := removeDLQSource
	t.Cleanup(func() { removeDLQSource = old })
	removeDLQSource = func(r *DeliveryRoot, path string) error {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			held = true
		} else {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		}
		return old(r, path)
	}
	if _, err := MoveToDLQ(openDeliveryRootForTest(t, root), "alice", "bad.md", "bad", "parse_error", "x"); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatal("slot registration could take the register lock in the middle of MoveToDLQ")
	}
}
