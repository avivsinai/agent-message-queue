package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestPrintLaunchPlanAuthorityPrecedesJSON(t *testing.T) {
	wrapper := &launch.Wrapper{Executable: "/bin/sh", Args: []string{"--profile", "team-gateway"}}
	cfg := launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{{
		Handle: "coder", Adapter: launch.ClaudeProvider,
		Command: []string{"claude", "--dangerously-skip-permissions"}, Wrapper: wrapper,
	}}}
	plan := launch.Plan{Agents: []launch.AgentPlan{{Handle: "coder", Provider: launch.ClaudeProvider,
		Argv: []string{"/bin/sh", "--profile", "team-gateway", "claude", "--dangerously-skip-permissions"}, Wrapper: wrapper}}}
	for _, dryRun := range []bool{false, true} {
		output, err := captureStdout(t, func() error { return printLaunchPlan(plan, cfg, "sha256:test", dryRun) })
		if err != nil {
			t.Fatal(err)
		}
		authority := strings.Index(output, "Authority:\n  coder: runs through wrapper /bin/sh with args [\"--profile\",\"team-gateway\"]\n"+
			"  coder: disables Claude Code permission prompts")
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
}

type authorityLaunchAdapter struct{ launchFixtureAdapter }

func (a authorityLaunchAdapter) PlanFresh(request launch.PlanRequest) (launch.AgentPlan, error) {
	argv := []string{"claude"}
	if slices.Contains(request.BypassArgs, "--dangerously-skip-permissions") {
		argv = append(argv, "--dangerously-skip-permissions")
	}
	argv = append(argv, request.LaunchNonce)
	return launch.AgentPlan{
		Handle: request.Handle, Argv: argv, Cwd: request.Cwd, AdapterMode: launch.AdapterModeMint,
		ResumePolicy: request.ResumePolicy, LaunchNonce: request.LaunchNonce, ConversationID: request.LaunchNonce,
		DynamicArgv: []launch.DynamicArg{{Index: len(argv) - 1, Kind: launch.DynamicArgLaunchNonce}},
	}, nil
}

func setupAuthorityLaunchFixture(t *testing.T) {
	t.Helper()
	project, _ := launchCLIFixture(t, "team")
	cfg := launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "team", Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
		Agents: []launch.ProjectAgentConfig{
			{Handle: "coder", Adapter: launch.ClaudeProvider, Command: []string{"claude", "--dangerously-skip-permissions"}, ResumePolicy: launch.ResumeFresh},
			{Handle: "reviewer", Adapter: launch.ClaudeProvider, Command: []string{"claude"}, ResumePolicy: launch.ResumeFresh},
		},
	}
	data, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, handle := range []string{"coder", "reviewer"} {
		if err := fsq.EnsureAgentDirs(filepath.Join(project, defaultCoopRoot, "team"), handle); err != nil {
			t.Fatal(err)
		}
	}
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{launch.ClaudeProvider: authorityLaunchAdapter{launchFixtureAdapter{available: true}}}, nil
	}
}

func TestRunLaunchAuthorityPrecedesTrustAndDryRunPlans(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("dry_run_%t", dryRun), func(t *testing.T) {
			setupAuthorityLaunchFixture(t)
			args := []string{"--session", "team", "--launcher", "commands"}
			if dryRun {
				args = append(args, "--dry-run")
			} else {
				launchIsTerminal = func() bool { return true }
				launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("n\n")) }
			}
			output, err := captureStdout(t, func() error { return runLaunch(args) })
			if GetExitCode(err) != ExitActionRequired {
				t.Fatalf("runLaunch error = %v, want action required", err)
			}
			authority := strings.Index(output, "Authority:\n  coder: disables Claude Code permission prompts")
			plan := strings.Index(output, "Launch plan (")
			if authority < 0 || plan < 0 || authority > plan {
				t.Fatalf("authority/plan order = %d/%d in %s", authority, plan, output)
			}
			if strings.Contains(output, "reviewer: disables Claude Code permission prompts") {
				t.Fatalf("safe seat inherited another handle's authority: %s", output)
			}
		})
	}
}

func TestRunLaunchDryRunJSONHasNoAuthorityPrefix(t *testing.T) {
	setupAuthorityLaunchFixture(t)
	output, err := captureStdout(t, func() error {
		return runLaunch([]string{"--session", "team", "--launcher", "commands", "--dry-run", "--json"})
	})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("runLaunch error = %v, want action required", err)
	}
	if strings.Contains(output, "Authority:") {
		t.Fatalf("JSON gained a text prefix: %s", output)
	}
	var result launch.ReconcileResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("dry-run JSON = %v\n%s", err, output)
	}
}

func TestPlanAuthorityLinesDeclarationCheck(t *testing.T) {
	cfg := launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{{Handle: "coder", Adapter: launch.ClaudeProvider, Command: []string{"claude", "--dangerously-skip-permissions"}}}}
	known := launch.AgentPlan{Handle: "coder", Provider: launch.ClaudeProvider, Argv: []string{"claude", "--dangerously-skip-permissions"}}
	for _, test := range []struct {
		name        string
		agents      []launch.AgentPlan
		wantLines   int
		wantErrCode int
	}{
		{name: "declared", agents: []launch.AgentPlan{known}, wantLines: 1},
		{name: "unknown_plan_agent", agents: []launch.AgentPlan{known, {Handle: "intruder"}}, wantErrCode: ExitActionRequired},
	} {
		t.Run(test.name, func(t *testing.T) {
			lines, err := planAuthorityLines(launch.Plan{Agents: test.agents}, cfg)
			if GetExitCode(err) != test.wantErrCode || len(lines) != test.wantLines {
				t.Fatalf("planAuthorityLines = %q, error=%v; want %d lines and exit %d", lines, err, test.wantLines, test.wantErrCode)
			}
		})
	}
}

func TestAuthorityBlockOmittedWithoutAuthority(t *testing.T) {
	cfg := launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{{Handle: "coder", Adapter: launch.ClaudeProvider, Command: []string{"claude", "--permission-mode", "plan"}}}}
	plan := launch.Plan{Agents: []launch.AgentPlan{{Handle: "coder", Provider: launch.ClaudeProvider, Argv: []string{"claude", "--permission-mode", "plan"}}}}
	output, err := captureStdout(t, func() error { return printLaunchPlan(plan, cfg, "sha256:test", true) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, "Authority:") {
		t.Fatalf("ordinary plan gained an authority block: %s", output)
	}
}
