package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestInstructionConfigureUnknownSeatCreatesNothing(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"version":1,"agents":["lead"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	err := runInstructionConfigure([]string{"--root", root, "--seat", "stranger", "--harness", "claude",
		"--native-session", "sess-abc", "--target-id", "cc-stranger", "--instance", "inst-abc", "--enable", "--json"})
	if err == nil {
		t.Fatal("unknown capture seat was accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "agents", "stranger")); !os.IsNotExist(err) {
		t.Fatalf("unknown seat created a mailbox directory: %v", err)
	}
}
