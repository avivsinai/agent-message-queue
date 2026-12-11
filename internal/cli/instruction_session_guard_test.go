package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/thread"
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

func TestNativeCaptureReceiverRefusesAgentSessionsAndClaude(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	input := instruction.TerminalInput{Harness: "claude", NativeSession: "sess-abc", Seat: "lead",
		TargetID: "cc-lead", Instance: "inst-abc", EventID: "agent-forged-owner-event",
		Interactive: true, Words: "arbitrary owner words", ObservedAt: time.Now().UTC()}
	for _, tc := range []struct {
		name    string
		agent   bool
		harness string
		want    string
	}{
		{name: "agent session", agent: true, harness: "pi", want: "unpinned owner terminal"},
		{name: "Claude generic receiver", harness: "claude", want: "unsupported native capture harness"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input.Harness = tc.harness
			t.Setenv(envClaudeSession, "")
			if tc.agent {
				t.Setenv(envClaudeSession, "an-agent-owned-session")
			}
			data, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			err = runNativeInstructionCapture([]string{"--root", root, "--me", "lead"}, bytes.NewReader(data))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("capture error = %v, want %q", err, tc.want)
			}
			if _, err := os.Stat(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), input.EventID+".md")); !os.IsNotExist(err) {
				t.Fatalf("refused receiver request wrote owner evidence: %v", err)
			}
		})
	}
}
