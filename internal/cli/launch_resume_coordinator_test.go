package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

// Review finding: a coordinator sees changed areas, never declaration values or runtime writes.
func TestAgentResumeRefusalNamesOnlySavedFactAreas(t *testing.T) {
	tests := []struct {
		name         string
		mutate       func(*launch.ProjectConfig)
		want         string
		remedySuffix string
	}{
		{"seats", func(cfg *launch.ProjectConfig) {
			cfg.Agents = append(cfg.Agents, launch.ProjectAgentConfig{Handle: "coder", Adapter: launch.ClaudeProvider, Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled})
		}, "seats", ""},
		{"models", func(cfg *launch.ProjectConfig) {
			cfg.Agents[0].Command = []string{"claude", "--model", "new-model-secret"}
		}, "models", " --resume-only"},
		{"flags", func(cfg *launch.ProjectConfig) {
			cfg.Agents[0].Env = map[string]string{"TOKEN": "new-environment-secret"}
		}, "flags", " --resume-only"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			project, state := launchCLIFixture(t, "collab")
			markResumeTestConversationReady(t, project)
			approveResumeTestPlan(t)

			cfg := readResumeTestConfig(t, project)
			test.mutate(&cfg)
			writeResumeTestConfig(t, project, cfg)
			for _, agent := range cfg.Agents {
				if err := fsq.EnsureAgentDirs(filepath.Join(project, defaultCoopRoot, "collab"), agent.Handle); err != nil {
					t.Fatal(err)
				}
			}
			beforeProject := snapshotLaunchTree(t, project)
			beforeState := snapshotLaunchTree(t, state)
			t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
			stdout, stderr, runErr := captureEnvOutput(t, func() error {
				return runLaunch([]string{"--session", "collab", "--resume-only", "--json"})
			})
			if GetExitCode(runErr) != ExitActionRequired {
				t.Fatalf("agent resume = exit %d, %v\n%s", GetExitCode(runErr), runErr, stdout)
			}
			var result launch.ReconcileResult
			if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.Reason != "untrusted_config_digest" {
				t.Fatalf("refusal = %s, %v", stdout, err)
			}
			if len(result.TrustAreas) != 1 || result.TrustAreas[0] != test.want {
				t.Fatalf("JSON areas = %v, want %s", result.TrustAreas, test.want)
			}
			wantRemedy := resumeTestRemedy(project, test.remedySuffix)
			if result.Remedy != wantRemedy {
				t.Fatalf("remedy = %q, want %q", result.Remedy, wantRemedy)
			}
			want := "declaration differs from approved plan: " + test.want
			if !strings.Contains(runErr.Error(), want) {
				t.Fatalf("refusal = %q, want %q", runErr, want)
			}
			for _, secret := range []string{"new-model-secret", "new-environment-secret", "path-secret"} {
				if strings.Contains(stdout+stderr+runErr.Error(), secret) {
					t.Fatalf("refusal exposes %q: %s %s %v", secret, stdout, stderr, runErr)
				}
			}
			if after := snapshotLaunchTree(t, project); !reflect.DeepEqual(after, beforeProject) {
				t.Fatalf("refusal changed project files: before=%v after=%v", beforeProject, after)
			}
			if after := snapshotLaunchTree(t, state); !reflect.DeepEqual(after, beforeState) {
				t.Fatalf("refusal changed trust files: before=%v after=%v", beforeState, after)
			}
		})
	}
}

func TestAgentResumeExplicitApprovedBackendIsNotDeclarationChange(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	markResumeTestConversationReady(t, project)
	approveResumeTestPlan(t)
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--launcher", launch.LauncherCommands, "--json"})
	})
	var result launch.ReconcileResult
	if json.Unmarshal([]byte(stdout), &result) != nil || result.Reason != "execute the emitted commands to complete launch" || len(result.TrustAreas) != 0 {
		t.Fatalf("explicit launcher = %v, %s", runErr, stdout)
	}
}

// Review finding: an unchanged program was blamed for declaration, mailbox,
// and session-state refusals.
func TestAgentResumeDoesNotInventProgramArea(t *testing.T) {
	tests := []struct {
		name            string
		before          func(*launch.ProjectConfig)
		mutate          func(*testing.T, string, *launch.ProjectConfig)
		wantMissingSeat string
	}{
		{
			name: "approved seat has no saved conversation",
			before: func(cfg *launch.ProjectConfig) {
				cfg.Agents = append(cfg.Agents, launch.ProjectAgentConfig{Handle: "coder", Adapter: launch.ClaudeProvider, Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled})
			},
			mutate: func(t *testing.T, project string, _ *launch.ProjectConfig) {
				if err := os.Remove(filepath.Join(project, defaultCoopRoot, "collab", "meta", "launch", "conversations", "coder.json")); err != nil {
					t.Fatal(err)
				}
			},
			wantMissingSeat: "coder",
		},
		{
			name: "command flags change place",
			before: func(cfg *launch.ProjectConfig) {
				cfg.Agents[0].Command = []string{"claude", "--verbose", "--model", "approved-model"}
			},
			mutate: func(_ *testing.T, _ string, cfg *launch.ProjectConfig) {
				cfg.Agents[0].Command = []string{"claude", "--model", "approved-model", "--verbose"}
			},
		},
		{
			name: "session folder is created again",
			mutate: func(t *testing.T, project string, _ *launch.ProjectConfig) {
				root := filepath.Join(project, defaultCoopRoot, "collab")
				// Review finding: deleting the folder let Linux reuse its inode, so the recreated folder kept its identity.
				if err := os.Rename(root, root+".old"); err != nil {
					t.Fatal(err)
				}
				if err := fsq.EnsureRootDirs(root); err != nil {
					t.Fatal(err)
				}
				if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
					t.Fatal(err)
				}
				markResumeTestConversationReady(t, project)
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "collab")
			if test.before != nil {
				cfg := readResumeTestConfig(t, project)
				test.before(&cfg)
				writeResumeTestConfig(t, project, cfg)
			}
			cfg := readResumeTestConfig(t, project)
			for _, agent := range cfg.Agents {
				if err := fsq.EnsureAgentDirs(filepath.Join(project, defaultCoopRoot, "collab"), agent.Handle); err != nil {
					t.Fatal(err)
				}
			}
			if len(cfg.Agents) > 1 {
				markResumeTestConversationReady(t, project, "claude", "coder")
			} else {
				markResumeTestConversationReady(t, project)
			}
			approveResumeTestPlan(t)
			cfg = readResumeTestConfig(t, project)
			test.mutate(t, project, &cfg)
			writeResumeTestConfig(t, project, cfg)
			t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
			stdout, _, runErr := captureEnvOutput(t, func() error {
				return runLaunch([]string{"--session", "collab", "--resume-only", "--json"})
			})
			var result launch.ReconcileResult
			if GetExitCode(runErr) != ExitActionRequired || json.Unmarshal([]byte(stdout), &result) != nil || result.Reason != "untrusted_config_digest" {
				t.Fatalf("resume = exit %d, %v, %s; want untrusted_config_digest", GetExitCode(runErr), runErr, stdout)
			}
			if test.wantMissingSeat != "" {
				found := false
				for _, agent := range result.Agents {
					if agent.Handle == test.wantMissingSeat && agent.Reason == "no_saved_conversation" {
						found = true
					}
				}
				if !found {
					t.Fatalf("seat reasons = %+v, want %s with no_saved_conversation", result.Agents, test.wantMissingSeat)
				}
			}
			if len(result.TrustAreas) != 0 {
				t.Fatalf("areas = %v, want none", result.TrustAreas)
			}
			if strings.Contains(stdout+runErr.Error(), "programs") || strings.Contains(stdout+runErr.Error(), "installed programs changed") {
				t.Fatalf("resume invented a program change: %s, %v", stdout, runErr)
			}
		})
	}
}

// Review finding: a pending seat made the printed resume command replace the full-team approval.
func TestAgentResumePendingSeatUsesGeneralRemedy(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	cfg := readResumeTestConfig(t, project)
	cfg.Agents = append(cfg.Agents, launch.ProjectAgentConfig{Handle: "coder", Adapter: launch.ClaudeProvider, Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled})
	writeResumeTestConfig(t, project, cfg)
	root := filepath.Join(project, defaultCoopRoot, "collab")
	if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
		t.Fatal(err)
	}
	markResumeTestConversationReady(t, project)
	markResumeTestConversationPending(t, project, "coder")
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	_, _, approveErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--launcher", launch.LauncherCommands})
	})
	if GetExitCode(approveErr) != ExitActionRequired || !strings.Contains(approveErr.Error(), "execute the emitted commands") {
		t.Fatalf("owner approval = exit %d, %v", GetExitCode(approveErr), approveErr)
	}

	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--json"})
	})
	var result launch.ReconcileResult
	if GetExitCode(runErr) != ExitActionRequired || json.Unmarshal([]byte(stdout), &result) != nil || result.Reason != "untrusted_config_digest" {
		t.Fatalf("resume = exit %d, %v, %s", GetExitCode(runErr), runErr, stdout)
	}
	stale := false
	for _, agent := range result.Agents {
		stale = stale || agent.Handle == "coder" && agent.Reason == launch.ReasonStaleConversation
	}
	if !stale {
		t.Fatalf("seat reasons = %+v, want pending coder to be stale", result.Agents)
	}
	wantRemedy := resumeTestRemedy(project, " --allow-fresh-fallback")
	if result.Remedy != wantRemedy {
		t.Fatalf("remedy = %q, want %q", result.Remedy, wantRemedy)
	}
}

// Review finding: dropping an explicit root made the pasted command select a different session root.
func TestAgentResumeRemedyRunsAgainstExplicitRoot(t *testing.T) {
	if runtime.GOOS == "windows" || testing.Short() {
		t.Skip("runs the printed command through a real shell")
	}
	project, _ := launchCLIFixture(t, "collab")
	cfg := readResumeTestConfig(t, project)
	cfg.Agents[0].ResumePolicy = launch.ResumeFresh
	writeResumeTestConfig(t, project, cfg)
	root := filepath.Join(project, "alt root", ".agent-mail", "zed")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--root", root, "--resume-only", "--json"})
	})
	var result launch.ReconcileResult
	if GetExitCode(runErr) != ExitActionRequired || json.Unmarshal([]byte(stdout), &result) != nil {
		t.Fatalf("explicit-root resume = exit %d, %v, %s", GetExitCode(runErr), runErr, stdout)
	}
	command := strings.TrimPrefix(result.Remedy, "from an owner terminal, run: ")

	binDir := t.TempDir()
	if err := os.Symlink(sharedTestAMQ(t), filepath.Join(binDir, "amq")); err != nil {
		t.Fatal(err)
	}
	provider := "#!/bin/sh\ncase \"$1\" in --version) echo '1.0.0 (Claude Code)' ;; --help) echo '--session-id <uuid> --resume [value]' ;; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(provider), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(sessionguard.ClaudeSessionEnv, "")
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	output, commandErr := cmd.CombinedOutput()
	if commandErr == nil || cmd.ProcessState.ExitCode() != ExitActionRequired ||
		!strings.Contains(string(output), "untrusted_config_digest") || strings.Contains(string(output), "not found") {
		t.Fatalf("pasted command = %q, exit %d, %v, output %s", command, cmd.ProcessState.ExitCode(), commandErr, output)
	}
	if !strings.Contains(command, "--root '"+root+"'") || strings.Contains(command, "--session") {
		t.Fatalf("pasted command = %q, want quoted explicit root", command)
	}
}

// Review finding: the printed resume command dropped the coordinator's --approve-pi.
func TestAgentResumeRemedyPreservesApprovePi(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	markResumeTestConversationReady(t, project)
	approveResumeTestPlan(t)
	cfg := readResumeTestConfig(t, project)
	cfg.Agents[0].Command = []string{"claude", "--model", "new-model"}
	writeResumeTestConfig(t, project, cfg)
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--approve-pi", "--json"})
	})
	var result launch.ReconcileResult
	if GetExitCode(runErr) != ExitActionRequired || json.Unmarshal([]byte(stdout), &result) != nil || result.Reason != "untrusted_config_digest" {
		t.Fatalf("resume = exit %d, %v, %s", GetExitCode(runErr), runErr, stdout)
	}
	wantRemedy := resumeTestRemedy(project, " --resume-only --approve-pi")
	if result.Remedy != wantRemedy {
		t.Fatalf("remedy = %q, want %q", result.Remedy, wantRemedy)
	}
}

// Review finding: the printed resume command opened a different terminal than the coordinator requested.
func TestAgentResumeRemedyPreservesExplicitLauncher(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	markResumeTestConversationReady(t, project)
	approveResumeTestPlan(t)
	cfg := readResumeTestConfig(t, project)
	cfg.Agents[0].Command = []string{"claude", "--model", "new-model"}
	writeResumeTestConfig(t, project, cfg)
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--launcher", launch.LauncherTMux, "--json"})
	})
	var result launch.ReconcileResult
	if GetExitCode(runErr) != ExitActionRequired || json.Unmarshal([]byte(stdout), &result) != nil || result.Reason != "untrusted_config_digest" {
		t.Fatalf("resume = exit %d, %v, %s", GetExitCode(runErr), runErr, stdout)
	}
	wantRemedy := resumeTestRemedy(project, " --resume-only --launcher tmux")
	if result.Remedy != wantRemedy {
		t.Fatalf("remedy = %q, want %q", result.Remedy, wantRemedy)
	}
}

// Review finding: a terminal coordinator saw only the owner-proof error, without the changed areas or remedy.
func TestAgentResumeInteractiveRefusalPrintsAreasAndRemedy(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	markResumeTestConversationReady(t, project)
	approveResumeTestPlan(t)
	cfg := readResumeTestConfig(t, project)
	cfg.Agents[0].Command = []string{"claude", "--model", "new-model"}
	writeResumeTestConfig(t, project, cfg)
	launchIsTerminal = func() bool { return true }
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	_, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only"})
	})
	if GetExitCode(runErr) != ExitContextMismatch || !strings.Contains(runErr.Error(), "owner-proof writes require an unpinned owner terminal") {
		t.Fatalf("terminal refusal = exit %d, %v", GetExitCode(runErr), runErr)
	}
	for _, want := range []string{"declaration differs from approved plan: models", resumeTestRemedy(project, " --resume-only")} {
		if !strings.Contains(runErr.Error(), want) {
			t.Fatalf("terminal refusal = %q, want %q", runErr, want)
		}
	}
}

// Review finding: the early declaration refusal hid the real missing-conversation cause.
func TestAgentResumeWithoutApprovalOrConversationReportsMissingConversation(t *testing.T) {
	launchCLIFixture(t, "collab")
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--json"})
	})
	var result launch.ReconcileResult
	if GetExitCode(runErr) != ExitActionRequired || json.Unmarshal([]byte(stdout), &result) != nil ||
		result.Reason != "no_saved_conversation" || len(result.TrustAreas) != 0 || result.Detail != "" {
		t.Fatalf("resume = exit %d, %v, %s", GetExitCode(runErr), runErr, stdout)
	}
}

// Review finding: a hub declaration must not hide the team's approval or the missing mailbox.
func TestAgentResumeFromHubNamesMissingDeclaredMailbox(t *testing.T) {
	team, _ := launchCLIFixture(t, "collab")
	markResumeTestConversationReady(t, team)
	approveResumeTestPlan(t)

	hub := t.TempDir()
	rootData, err := json.Marshal(map[string]string{"root": filepath.Join(team, defaultCoopRoot)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hub, ".amqrc"), rootData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(hub, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	hubConfig, err := launch.MarshalProjectConfig(launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "collab", Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
		Agents: []launch.ProjectAgentConfig{{Handle: "coordinator", Adapter: launch.ClaudeProvider, Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hub, setupConfigPath), hubConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(hub)
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--json"})
	})
	if runErr == nil || !strings.Contains(runErr.Error(), `mailbox for "coordinator" is missing at root`) || strings.Contains(runErr.Error(), "no owner-approved plan") {
		t.Fatalf("hub resume = %v, %s", runErr, stdout)
	}
}

// Review finding: owner confirmation EOF now includes the changed declaration areas on a plain launch too.
func TestOwnerPlainLaunchConfirmationFailurePrintsChangedAreas(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	markResumeTestConversationReady(t, project)
	approveResumeTestPlan(t)
	cfg := readResumeTestConfig(t, project)
	cfg.Agents[0].Command = []string{"claude", "--model", "new-model"}
	writeResumeTestConfig(t, project, cfg)
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("")) }
	_, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab"})
	})
	want := "EOF: declaration differs from approved plan: models\n" +
		"the launch plan requires the owner's trust confirmation: run amq launch from an owner terminal outside an agent session and confirm it, or pass a trust_exact_subject decision with --apply from that terminal"
	if GetExitCode(runErr) != ExitActionRequired || runErr.Error() != want {
		t.Fatalf("plain owner refusal = exit %d, %q, want %q", GetExitCode(runErr), runErr, want)
	}
}

// Review finding: an excluded seat's declared argument must not reach owner-facing remedies.
func TestAgentResumeExcludedArgumentDoesNotExposeValue(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	if err := fsq.EnsureAgentDirs(filepath.Join(project, defaultCoopRoot, "collab"), "coder"); err != nil {
		t.Fatal(err)
	}
	cfg := readResumeTestConfig(t, project)
	secret := "sk-SECRET-123"
	cfg.Agents[0].Command = []string{"claude", "--api-" + "key=" + secret}
	cfg.Agents[0].ResumePolicy = launch.ResumeFresh
	cfg.Agents = append(cfg.Agents, launch.ProjectAgentConfig{
		Handle: "coder", Adapter: launch.ClaudeProvider, Command: []string{"claude"}, ResumePolicy: launch.ResumeFresh,
	})
	writeResumeTestConfig(t, project, cfg)
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--json"})
	})
	var result launch.ReconcileResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode resume result: %v, output %q", err, stdout)
	}
	if GetExitCode(runErr) != ExitActionRequired || !strings.Contains(result.Remedy, "provider_arguments_changed") ||
		strings.Contains(result.Remedy, secret) || strings.Contains(result.Remedy, "amq launch") {
		t.Fatalf("JSON refusal = exit %d, %v, remedy %q", GetExitCode(runErr), runErr, result.Remedy)
	}
	launchIsTerminal = func() bool { return true }
	_, _, runErr = captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only"})
	})
	if GetExitCode(runErr) != ExitContextMismatch || !strings.Contains(runErr.Error(), "provider_arguments_changed") ||
		strings.Contains(runErr.Error(), secret) || strings.Contains(runErr.Error(), "amq launch") {
		t.Fatalf("terminal refusal = exit %d, %v", GetExitCode(runErr), runErr)
	}
}

// Review finding: agent dry-run must print the plan instead of returning an early refusal.
func TestAgentResumeDryRunPrintsPlan(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	markResumeTestConversationReady(t, project)
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--dry-run"})
	})
	if GetExitCode(runErr) != ExitActionRequired || !strings.Contains(runErr.Error(), "untrusted_config_digest") ||
		!strings.Contains(stdout, "Launch plan (dry-run,") || !strings.Contains(stdout, `"/usr/bin/true"`) {
		t.Fatalf("agent dry-run = exit %d, %v\n%s", GetExitCode(runErr), runErr, stdout)
	}
}

func resumeTestRemedy(project, suffix string) string {
	return "from an owner terminal, run: cd " + project + " && amq launch --session collab" + suffix
}

func readResumeTestConfig(t *testing.T, project string) launch.ProjectConfig {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(project, setupConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := launch.ParseProjectConfig(filepath.Join(project, setupConfigPath), data)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func writeResumeTestConfig(t *testing.T, project string, cfg launch.ProjectConfig) {
	t.Helper()
	data, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func approveResumeTestPlan(t *testing.T) {
	t.Helper()
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	_, _, approveErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only"})
	})
	if GetExitCode(approveErr) != ExitActionRequired || !strings.Contains(approveErr.Error(), "execute the emitted commands") {
		t.Fatalf("owner approval = exit %d, %v", GetExitCode(approveErr), approveErr)
	}
}

func markResumeTestConversationReady(t *testing.T, project string, handles ...string) {
	t.Helper()
	const nativeID = "11111111-1111-4111-8111-111111111111"
	if len(handles) == 0 {
		handles = []string{"claude"}
	}
	root := filepath.Join(project, defaultCoopRoot, "collab")
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(deliveryRoot, nativeID)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handles...); err != nil {
		t.Fatal(err)
	}
	for i, handle := range handles {
		conversationID := strings.Repeat(string(rune('1'+i)), 8) + "-1111-4111-8111-111111111111"
		record := launch.ConversationRecord{
			Version: launch.ConversationVersion, Handle: handle, State: launch.CaptureReady, LaunchNonce: nativeID,
			Identity: launch.ConversationIdentity{Provider: launch.ClaudeProvider, ID: conversationID},
			ExecutionEvidence: &launch.ConversationExecutionEvidence{
				Backend: launch.LauncherCommands, Profile: launch.CommandsProfile().Identity(), Outcome: launch.OutcomeCreated,
				LaunchNonce: nativeID, ConversationID: conversationID,
			},
		}
		if err := launch.WriteConversation(deliveryRoot, lease, record); err != nil {
			t.Fatal(err)
		}
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := deliveryRoot.Close(); err != nil {
		t.Fatal(err)
	}
}

func markResumeTestConversationPending(t *testing.T, project, handle string) {
	t.Helper()
	const nativeID = "11111111-1111-4111-8111-111111111111"
	root := filepath.Join(project, defaultCoopRoot, "collab")
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(deliveryRoot, nativeID)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	record := launch.ConversationRecord{Version: launch.ConversationVersion, Handle: handle, State: launch.CapturePending, LaunchNonce: nativeID}
	if err := launch.WriteConversation(deliveryRoot, lease, record); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := deliveryRoot.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestTrustFactsDoNotExposeDeclarationValues(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	configPath := filepath.Join(project, setupConfigPath)
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := launch.ParseProjectConfig(configPath, data)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents[0].Env = map[string]string{"TOKEN": "model-secret flag-secret environment-secret"}
	cfg.Agents[0].Cwd = "path-secret"
	data, err = launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, "path-secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	_, _, approveErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--launcher", launch.LauncherCommands})
	})
	if GetExitCode(approveErr) != ExitActionRequired || !strings.Contains(approveErr.Error(), "execute the emitted commands") {
		t.Fatalf("owner approval = exit %d, %v", GetExitCode(approveErr), approveErr)
	}
	stateDir, err := launchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err := launch.OpenSessionTrustStore(stateDir, project, "", filepath.Join(project, defaultCoopRoot, "collab"))
	if err != nil {
		t.Fatal(err)
	}
	record, err := os.ReadFile(filepath.Join(filepath.Dir(store.Path()), "facts.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"model-secret", "flag-secret", "environment-secret", "path-secret"} {
		if strings.Contains(string(record), secret) {
			t.Fatalf("trust facts expose %q: %s", secret, record)
		}
	}
	authority, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(authority), `"facts"`) {
		t.Fatalf("authority record embeds facts: %s", authority)
	}
}
