package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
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

// #2718: normal launch text hid the operator remedy in JSON diagnostics.
func TestLaunchTextRefusesCommittedPiApproval(t *testing.T) {
	for _, flag := range []string{"--approve", "-a"} {
		t.Run(flag, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "collab")
			provider := filepath.Join(t.TempDir(), "pi")
			if err := os.WriteFile(provider, []byte("executable"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", filepath.Dir(provider)+string(os.PathListSeparator)+os.Getenv("PATH"))
			cfg := launch.ProjectConfig{Schema: launch.ProjectConfigSchema, DefaultSession: "collab", Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
				Agents: []launch.ProjectAgentConfig{{Handle: "claude", Adapter: "pi", Command: []string{"pi", flag}, ResumePolicy: launch.ResumeFresh}}}
			data, err := launch.MarshalProjectConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
				t.Fatal(err)
			}
			launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
				return map[string]launch.HarnessAdapter{"pi": launchFixtureAdapter{name: launch.PiProvider, available: true}}, nil
			}
			agentDir := t.TempDir()
			t.Setenv("PI_CODING_AGENT_DIR", agentDir)
			trust, err := json.Marshal(map[string]bool{project: false})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), trust, 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, err = captureEnvOutput(t, func() error { return runLaunch([]string{"--launcher", "commands"}) })
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "pi_approval_requires_operator") || !strings.Contains(err.Error(), "--approve-pi") {
				t.Fatalf("launch text error = %v, exit %d", err, GetExitCode(err))
			}
		})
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
