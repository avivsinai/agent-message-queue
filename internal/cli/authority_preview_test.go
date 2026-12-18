package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestPrintLaunchPlanAuthorityPrecedesJSON(t *testing.T) {
	cfg := launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{{
		Handle: "coder", Adapter: launch.ClaudeProvider,
		Command: []string{"claude", "--dangerously-skip-permissions"},
	}}}
	plan := launch.Plan{Agents: []launch.AgentPlan{{Handle: "coder", Argv: []string{"claude", "--dangerously-skip-permissions"}}}}
	for _, dryRun := range []bool{false, true} {
		output, err := captureStdout(t, func() error { return printLaunchPlan(plan, cfg, "sha256:test", dryRun) })
		if err != nil {
			t.Fatal(err)
		}
		authority := strings.Index(output, "Authority:\n  coder: disables Claude Code permission prompts")
		plan := strings.Index(output, "Launch plan (")
		if authority < 0 || plan < 0 || authority > plan {
			t.Fatalf("authority/plan order = %d/%d in %s", authority, plan, output)
		}
	}
}

func TestSetupPreviewAuthorityPrecedesAgents(t *testing.T) {
	preview := setupPreview{
		ProjectRoot: "/repo", Digest: "sha256:test",
		Agents: []launch.ProjectAgentConfig{{Handle: "coder", Adapter: launch.CodexProvider, Command: []string{"codex", "--yolo"}}},
		Layout: launch.LayoutIntent{Type: launch.LayoutColumns}, LauncherPreference: []string{launch.LauncherCommands},
	}
	output, err := captureStdout(t, func() error { return printSetupPreview(preview) })
	if err != nil {
		t.Fatal(err)
	}
	authority := strings.Index(output, "Authority:\n  coder: disables Codex approval prompts and sandbox enforcement (--yolo)")
	agents := strings.Index(output, "Agents:\n")
	if authority < 0 || agents < 0 || authority > agents {
		t.Fatalf("authority/agents order = %d/%d in %s", authority, agents, output)
	}
	if preview.Digest != "sha256:test" {
		t.Fatalf("preview digest changed to %q", preview.Digest)
	}
}

func TestAuthorityJSONOutputHasNoTextPrefix(t *testing.T) {
	setupProjectFixture(t, "claude")
	fleet, err := launch.MarshalProjectConfig(launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "team",
		Agents: []launch.ProjectAgentConfig{{Handle: "coder", Adapter: launch.ClaudeProvider, Command: []string{"claude", "--dangerously-skip-permissions"}, ResumePolicy: launch.ResumeFresh}},
		Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
	})
	if err != nil {
		t.Fatal(err)
	}
	fleetPath := filepath.Join(t.TempDir(), "fleet.json")
	if err := os.WriteFile(fleetPath, fleet, 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"--fleet", fleetPath, "--root", filepath.Join(t.TempDir(), "hub"), "--launcher-preference", "commands", "--preview", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var setup setupResult
	if err := json.Unmarshal([]byte(output), &setup); err != nil {
		t.Fatalf("setup JSON has a text prefix or changed shape: %v\n%s", err, output)
	}

	result := launch.ReconcileResult{Session: "team", Plan: &launch.Plan{Agents: []launch.AgentPlan{{Handle: "coder", Argv: []string{"claude", "--dangerously-skip-permissions"}}}}}
	output, err = captureStdout(t, func() error { return outputLaunchResult(true, result) })
	if err != nil {
		t.Fatal(err)
	}
	var decoded launch.ReconcileResult
	if err := json.Unmarshal([]byte(output), &decoded); err != nil {
		t.Fatalf("launch JSON has a text prefix or changed shape: %v\n%s", err, output)
	}
}

func TestAuthorityBlockOmittedWithoutAuthority(t *testing.T) {
	cfg := launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{{Handle: "coder", Adapter: launch.ClaudeProvider, Command: []string{"claude", "--permission-mode", "plan"}}}}
	plan := launch.Plan{Agents: []launch.AgentPlan{{Handle: "coder", Argv: []string{"claude", "--permission-mode", "plan"}}}}
	output, err := captureStdout(t, func() error { return printLaunchPlan(plan, cfg, "sha256:test", true) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, "Authority:") {
		t.Fatalf("ordinary plan gained an authority block: %s", output)
	}
}
