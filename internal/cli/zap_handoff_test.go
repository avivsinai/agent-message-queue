//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found the handoff lock opened before the queue was admitted.
func TestHandoffAdmitsBeforeLock(t *testing.T) {
	root, _ := handoffFixture(t)
	base, familyErr := zapgate.FamilyBase(root)
	if familyErr != nil {
		t.Fatal(familyErr)
	}
	if err := zapgate.SlotAdd(base, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	args := []string{"--root", root, "--me", "bob", "--bead", "demo-x1", "--to", "carol", "--commit", handoffTestCommit, "--body", "first", "--json"}
	if err := runHandoff(args); err == nil || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") {
		t.Fatalf("paused handoff: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "agents", "bob", handoffLockName)); !os.IsNotExist(err) {
		t.Fatalf("paused handoff opened lock: %v", err)
	}
	if err := zapgate.Resume(root); err != nil {
		t.Fatal(err)
	}
	if err := runHandoff(args); err != nil {
		t.Fatal(err)
	}
	if got := len(inboxMessages(t, root, "carol")); got != 1 {
		t.Fatalf("delivered %d", got)
	}
}
