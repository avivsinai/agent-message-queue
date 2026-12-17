package cli

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestSetupCommittedConfigAcceptsLaunchTrustAndBypassFlags(t *testing.T) {
	project := t.TempDir()
	cfg := launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{
		{Handle: "claude", Adapter: "claude", Command: []string{"claude", "--dangerously-skip-permissions"}},
		{Handle: "codex", Adapter: "codex", Command: []string{"codex", "--dangerously-bypass-approvals-and-sandbox"}},
		{Handle: "pi", Adapter: "pi", Command: []string{"pi", "--approve"}},
		{Handle: "pi-no", Adapter: "pi", Command: []string{"pi", "--no-approve"}},
		{Handle: "agy", Adapter: "agy", Command: []string{"agy", "--dangerously-skip-permissions"}},
	}}
	adapters := []launch.HarnessAdapter{
		launch.NewClaudeAdapter("claude"), launch.NewCodexAdapter("codex"),
		launch.NewPiAdapter("pi"), launch.NewAgyAdapter("agy"),
	}
	if err := validateSetupCommittedConfig(cfg, project, adapters); err != nil {
		t.Fatalf("setup rejected flags accepted by launch: %v", err)
	}
}
