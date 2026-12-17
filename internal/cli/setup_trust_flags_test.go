package cli

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestSetupCommittedConfigAcceptsLaunchTrustAndBypassFlags(t *testing.T) {
	project := t.TempDir()
	cfg := launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{
		{Handle: "claude", Adapter: "claude", Command: []string{"claude", "--dangerously-skip-permissions"}},
		{Handle: "claude-mode", Adapter: "claude", Command: []string{"claude", "--permission-mode", "bypassPermissions"}},
		{Handle: "codex", Adapter: "codex", Command: []string{"codex", "--dangerously-bypass-approvals-and-sandbox"}},
		{Handle: "codex-yolo", Adapter: "codex", Command: []string{"codex", "--yolo"}},
		{Handle: "pi", Adapter: "pi", Command: []string{"pi", "--approve"}},
		{Handle: "pi-a", Adapter: "pi", Command: []string{"pi", "-a"}},
		{Handle: "pi-no", Adapter: "pi", Command: []string{"pi", "--no-approve"}},
		{Handle: "pi-na", Adapter: "pi", Command: []string{"pi", "-na"}},
		{Handle: "agy", Adapter: "agy", Command: []string{"agy", "--dangerously-skip-permissions"}},
	}}
	if err := validateSetupCommittedConfig(cfg, project, setupHarnessAdapters()); err != nil {
		t.Fatalf("setup rejected flags accepted by launch: %v", err)
	}
}
