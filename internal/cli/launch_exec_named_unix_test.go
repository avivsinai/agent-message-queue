//go:build darwin || linux

package cli

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// A managed codex launch with named effective starts the existing naming
// sidecar with <session>/<handle> before the wrapper execs the provider.
func TestManagedCodexLaunchStartsNamingSidecar(t *testing.T) {
	old := startCoopNamedTUIInjector
	t.Cleanup(func() { startCoopNamedTUIInjector = old })
	var gotName, gotBinary, gotHarness, gotRoot, gotHandle string
	calls := 0
	startCoopNamedTUIInjector = func(name, cmdName, harnessName, root, handle string, _ time.Time, createdChatID string) error {
		calls++
		gotName, gotBinary, gotHarness, gotRoot, gotHandle = name, cmdName, harnessName, root, handle
		if createdChatID != "" {
			t.Errorf("createdChatID = %q, want empty for a managed launch", createdChatID)
		}
		return nil
	}
	t.Setenv(envSession, "session1")
	ticket := launch.ExecutionTicket{
		Handle:   "codex",
		Provider: launch.CodexProvider,
		Execution: &launch.PrepareExecutionOptions{
			Named: true,
		},
	}
	startManagedCodexNaming(ticket, "/queue/session1", time.Now())
	if calls != 1 {
		t.Fatalf("naming sidecar calls = %d, want 1", calls)
	}
	if gotName != "session1/codex" {
		t.Errorf("name = %q, want session1/codex", gotName)
	}
	if gotBinary != "codex" || gotHarness != harness.Codex {
		t.Errorf("binary/harness = %q/%q, want codex/%q", gotBinary, gotHarness, harness.Codex)
	}
	if gotRoot != "/queue/session1" || gotHandle != "codex" {
		t.Errorf("root/handle = %q/%q", gotRoot, gotHandle)
	}
}

func TestManagedCodexNamingSkippedWithoutNamedOrOnDaemonSeat(t *testing.T) {
	old := startCoopNamedTUIInjector
	t.Cleanup(func() { startCoopNamedTUIInjector = old })
	calls := 0
	startCoopNamedTUIInjector = func(string, string, string, string, string, time.Time, string) error {
		calls++
		return nil
	}
	t.Setenv(envSession, "session1")
	base := launch.ExecutionTicket{
		Handle:    "codex",
		Provider:  launch.CodexProvider,
		Execution: &launch.PrepareExecutionOptions{Named: false},
	}
	startManagedCodexNaming(base, "/queue/session1", time.Now())
	daemon := base
	daemon.Execution = &launch.PrepareExecutionOptions{Named: true}
	daemon.PreSpawnAcquire = true
	startManagedCodexNaming(daemon, "/queue/session1", time.Now())
	claude := base
	claude.Provider = launch.ClaudeProvider
	claude.Execution = &launch.PrepareExecutionOptions{Named: true}
	startManagedCodexNaming(claude, "/queue/session1", time.Now())
	if calls != 0 {
		t.Fatalf("naming sidecar calls = %d, want 0 (unnamed, daemon seat, non-codex)", calls)
	}
}
