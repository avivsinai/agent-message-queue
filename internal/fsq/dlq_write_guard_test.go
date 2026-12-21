//go:build unix

package fsq

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMoveToDLQHoldsWriteGuardAcrossSourceRemove(t *testing.T) {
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

	depth := 0
	heldAtRemove := false
	writeGuardMu.Lock()
	prevGuard := writeGuardFn
	writeGuardFn = func(string) (func(), error) {
		depth++
		return func() { depth-- }, nil
	}
	writeGuardMu.Unlock()
	t.Cleanup(func() {
		writeGuardMu.Lock()
		writeGuardFn = prevGuard
		writeGuardMu.Unlock()
	})

	old := removeDLQSource
	t.Cleanup(func() { removeDLQSource = old })
	removeDLQSource = func(r *DeliveryRoot, path string) error {
		heldAtRemove = depth > 0
		return old(r, path)
	}
	if _, err := MoveToDLQ(openDeliveryRootForTest(t, root), "alice", "bad.md", "bad", "parse_error", "x"); err != nil {
		t.Fatal(err)
	}
	if !heldAtRemove {
		t.Fatal("write guard was released before removeDLQSource completed during MoveToDLQ")
	}
	if depth != 0 {
		t.Fatalf("write guard leaked %d unreleased hold(s)", depth)
	}
}
