//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// A managed codex launch with named effective flows through the production
// coop wrapper flags without the managed --named refusal, and the wrapper
// starts the existing naming sidecar with <session>/<handle> and the trusted
// absolute provider executable the sidecar stats.
func TestManagedCodexLaunchStartsNamingSidecar(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin = filepath.Clean(bin)
	ticket := launch.ExecutionTicket{
		Provider:           launch.CodexProvider,
		Handle:             "codex",
		ProviderExecutable: bin,
		TargetArgv:         []string{bin},
		Execution:          &launch.PrepareExecutionOptions{Named: true, WakeMode: "enabled"},
	}
	t.Setenv(launch.InternalLaunchNonceEnv, "nonce")
	t.Setenv(envSession, "session1")

	var c coopExecRun
	args, _ := c.defineFlags([]string{"--root", t.TempDir(), "--me", "codex", "--named", bin})
	if err := c.fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := refuseManagedNameFlagOnWrapperArgs(&c, &ticket); err != nil {
		t.Fatalf("ticket-backed --named refused: %v", err)
	}

	old := startCoopNamedTUIInjector
	t.Cleanup(func() { startCoopNamedTUIInjector = old })
	var gotName, gotHarness, gotRoot, gotHandle string
	calls := 0
	startCoopNamedTUIInjector = func(name, cmdName, harnessName, root, handle string, _ time.Time, createdChatID string) error {
		calls++
		gotName, gotHarness, gotRoot, gotHandle = name, harnessName, root, handle
		if createdChatID != "" {
			t.Errorf("createdChatID = %q, want empty for a managed launch", createdChatID)
		}
		if cmdName != bin {
			t.Errorf("provider path reached the sidecar as %q, want the absolute executable %q", cmdName, bin)
		}
		if _, err := captureCodexNamingTarget(cmdName); err != nil {
			t.Errorf("captureCodexNamingTarget(%q): %v", cmdName, err)
		}
		return nil
	}
	startManagedCodexNaming(ticket, t.TempDir(), time.Now())
	if calls != 1 {
		t.Fatalf("naming sidecar calls = %d, want 1", calls)
	}
	if gotName != "session1/codex" {
		t.Errorf("name = %q, want session1/codex", gotName)
	}
	if gotHarness != harness.Codex || gotHandle != "codex" {
		t.Errorf("harness/handle = %q/%q", gotHarness, gotHandle)
	}
	if gotRoot == "" {
		t.Error("sidecar root is empty")
	}
}

// The managed --named refusal still rejects a caller-supplied --named that
// no prepared ticket authenticates.
func TestManagedNamedFlagWithoutTicketIsRefused(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(launch.InternalLaunchNonceEnv, "nonce")
	var c coopExecRun
	args, _ := c.defineFlags([]string{"--root", t.TempDir(), "--me", "codex", "--named", bin})
	if err := c.fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := refuseManagedNameFlagOnWrapperArgs(&c, nil); err == nil {
		t.Fatal("--named without an authenticating ticket was accepted, want refusal")
	}
	unnamed := &launch.ExecutionTicket{
		Provider:   launch.CodexProvider,
		Handle:     "codex",
		Execution:  &launch.PrepareExecutionOptions{Named: false},
		TargetArgv: []string{bin},
	}
	if err := refuseManagedNameFlagOnWrapperArgs(&c, unnamed); err == nil {
		t.Fatal("--named with a ticket that does not carry Named was accepted, want refusal")
	}
}
