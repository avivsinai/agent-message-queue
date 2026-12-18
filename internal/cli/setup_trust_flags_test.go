package cli

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// #2718: setup refused provider trust flags that launch accepted.
func TestSetupCommittedConfigAcceptsLaunchTrustAndBypassFlags(t *testing.T) {
	project := t.TempDir()
	cfg := launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{
		{Handle: "claude", Adapter: "claude", Command: []string{"claude", "--dangerously-skip-permissions"}},
		{Handle: "claude-mode", Adapter: "claude", Command: []string{"claude", "--permission-mode", "bypassPermissions"}},
		{Handle: "codex", Adapter: "codex", Command: []string{"codex", "--dangerously-bypass-approvals-and-sandbox"}},
		{Handle: "codex-yolo", Adapter: "codex", Command: []string{"codex", "--yolo"}},
		{Handle: "pi-no", Adapter: "pi", Command: []string{"pi", "--no-approve"}},
		{Handle: "pi-na", Adapter: "pi", Command: []string{"pi", "-na"}},
		{Handle: "agy", Adapter: "agy", Command: []string{"agy", "--dangerously-skip-permissions"}},
	}}
	if err := validateSetupCommittedConfig(cfg, project, setupHarnessAdapters()); err != nil {
		t.Fatalf("setup rejected flags accepted by launch: %v", err)
	}
}

// #2718: a cloned project could override the operator's saved Pi denial.
func TestSetupCommittedPiApprovalRequiresOperatorOptIn(t *testing.T) {
	for _, flag := range []string{"--approve", "-a"} {
		t.Run(flag, func(t *testing.T) {
			cfg := launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{{Handle: "pi", Adapter: "pi", Command: []string{"pi", flag}}}}
			err := validateSetupCommittedConfig(cfg, t.TempDir(), setupHarnessAdapters())
			if err == nil || !strings.Contains(err.Error(), flag) || !strings.Contains(err.Error(), "--approve-pi") {
				t.Fatalf("setup approval error = %v, want %s and --approve-pi", err, flag)
			}
		})
	}
}
