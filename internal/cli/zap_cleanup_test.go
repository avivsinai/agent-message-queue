//go:build unix

package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found --mailbox returned before the normal cleanup admission.
func TestMailboxCleanupRespectsPause(t *testing.T) {
	root, _ := probeZapRoot(t)
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	if err := cleanupMailbox(root, "bob", false, false, true); err == nil || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") {
		t.Errorf("expected pause refusal, got %v", err)
	}
	if _, err := os.Stat(fsq.AgentBase(root, "bob")); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Resume(root); err != nil {
		t.Fatal(err)
	}
	if err := cleanupMailbox(root, "bob", false, false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fsq.AgentBase(root, "bob")); !os.IsNotExist(err) {
		t.Fatalf("mailbox still exists: %v", err)
	}
}
