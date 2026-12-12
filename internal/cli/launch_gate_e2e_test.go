//go:build !windows

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestLaunchChecksSeatGateWithRealBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the real amq binary")
	}
	binDir := t.TempDir()
	amqBinary := resolveRealAMQBinary(t)
	if filepath.Dir(amqBinary) != binDir {
		if err := os.Symlink(amqBinary, filepath.Join(binDir, "amq")); err != nil {
			t.Fatal(err)
		}
	}
	provider := filepath.Join(binDir, launch.CodexProvider)
	if err := os.WriteFile(provider, []byte("#!/bin/sh\ncase \"$1\" in\n  --version) echo \"codex 0.147.0\" ;;\n  --help) echo \"--help\" ;;\nesac\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("warns and continues when the policy is disabled", func(t *testing.T) {
		fixture := newPublicLaunchE2EFixture(t, binDir, launch.LauncherCommands)
		writeCodexLegacyLaunchFixture(t, fixture, false)
		stdout, stderr, exit := runRealAMQWithExit(t, amqBinary, fixture.project, fixture.env(),
			"launch", "--dry-run", "--json", "--launcher", launch.LauncherCommands)
		if exit != ExitSuccess {
			t.Fatalf("exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var result launch.ReconcileResult
		decodeRealLaunchJSON(t, stdout, &result)
		if result.Reason != "" || len(result.Agents) != 1 || result.Agents[0].Reason != "identity_contract_unsupported" {
			t.Fatalf("launch did not reach ordinary adapter validation: %#v", result)
		}
		if !strings.Contains(string(stderr), "warning:") || !strings.Contains(string(stderr), "codex") || !strings.Contains(string(stderr), "ungated") {
			t.Fatalf("missing ungated-seat warning: %q", stderr)
		}
	})

	t.Run("refuses an ungated seat when the policy is enabled", func(t *testing.T) {
		fixture := newPublicLaunchE2EFixture(t, binDir, launch.LauncherCommands)
		writeCodexLegacyLaunchFixture(t, fixture, true)
		stdout, stderr, exit := runRealAMQWithExit(t, amqBinary, fixture.project, fixture.env(),
			"launch", "--json", "--launcher", launch.LauncherCommands)
		if exit != ExitActionRequired {
			t.Fatalf("exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var result launch.ReconcileResult
		decodeRealLaunchJSON(t, stdout, &result)
		if result.Reason != "gate_adapter_unavailable" || len(result.Agents) != 1 || result.Agents[0].Handle != "codex" {
			t.Fatalf("gate refusal = %#v", result)
		}
		assertNoLaunchBinding(t, fixture.sessionRoot)
	})

	t.Run("public apply refuses before creating a layout", func(t *testing.T) {
		fixture := newPublicLaunchE2EFixture(t, binDir, launch.LauncherCommands)
		writeCodexLegacyLaunchFixture(t, fixture, true)
		intent := fixture.intent(launchapi.ResumePolicyFresh, false)
		intent.Participants = intent.Participants[:1]
		intent.Participants[0].Handle = "codex"
		intent.Participants[0].Executable = provider
		intentPath := writeLaunchIntentE2E(t, intent)
		stdout, stderr, exit := runRealAMQWithExit(t, amqBinary, fixture.project, fixture.env(),
			"launch", "--plan", intentPath, "--prepare", "--json", "--launcher", launch.LauncherCommands)
		if exit != ExitSuccess && exit != ExitActionRequired {
			t.Fatalf("Prepare exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var prepared launchapi.PrepareResultV1
		decodeRealLaunchJSON(t, stdout, &prepared)
		applyPath := writeApplyRequestE2E(t, fixture.request(intent, launch.LauncherCommands), prepared)
		stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, fixture.project, fixture.env(), "launch", "--apply", applyPath, "--json")
		if exit != ExitActionRequired {
			t.Fatalf("Apply exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var applied launchapi.ApplyResultV1
		decodeRealLaunchJSON(t, stdout, &applied)
		if applied.ReasonCode != "gate_adapter_unavailable" || applied.Disposition != launchapi.MutationDispositionNotAppliedV1 {
			t.Fatalf("Apply result = %#v", applied)
		}
		if !strings.Contains(string(stderr), "one_way_actions.enabled") {
			t.Fatalf("Apply failure detail missing from stderr: %q", stderr)
		}
		assertNoLaunchBinding(t, fixture.sessionRoot)
	})
}

func writeCodexLegacyLaunchFixture(t *testing.T, fixture publicLaunchE2EFixture, gateEnabled bool) {
	t.Helper()
	projectData, err := launch.MarshalProjectConfig(launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "collab", Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
		Agents: []launch.ProjectAgentConfig{{Handle: "codex", Adapter: launch.CodexProvider, Command: []string{launch.CodexProvider}, ResumePolicy: launch.ResumeEnabled}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.project, setupConfigPath), projectData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(fixture.sessionRoot, "codex"); err != nil {
		t.Fatal(err)
	}
	config := `{"version":1,"agents":["codex"]}`
	if gateEnabled {
		config = `{"version":1,"agents":["codex"],"one_way_actions":{"enabled":true}}`
	}
	for _, root := range []string{filepath.Dir(fixture.sessionRoot), fixture.sessionRoot} {
		if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
