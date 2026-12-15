package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func clearInstructionAgentMarkers(t *testing.T) {
	t.Helper()
	for _, name := range []string{envClaudeSession, "CLAUDE_CODE_HOST_SESSION_ID", "CODEX_THREAD_ID", sessionguard.PiSessionEnv, sessionguard.ManagedSessionEnv} {
		t.Setenv(name, "")
	}
}

func TestCaptureConfigurationRefusesAnAgentSession(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	t.Setenv(envClaudeSession, "an-agent-owned-claude-session")
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	err := runInstructionConfigure([]string{"--root", root, "--me", "user", "--seat", "lead", "--harness", "claude",
		"--native-session", "sess-abc", "--target-id", "cc-lead", "--instance", "inst-abc", "--enable", "--json"})
	t.Logf("configuration refusal: %v", err)
	if err == nil || !strings.Contains(err.Error(), "outside an agent session") {
		t.Fatalf("agent configuration error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "agents", "lead", "extensions", "instructions", "capture.json")); !os.IsNotExist(err) {
		t.Fatalf("agent session wrote capture settings: %v", err)
	}
}
