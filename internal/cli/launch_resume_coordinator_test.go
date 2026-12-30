package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

// Issue #3200: a coordinator sees changed areas, never declaration values or runtime writes.
func TestAgentResumeRefusalNamesOnlySavedFactAreas(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(*launch.ProjectConfig)
		extraArg []string
		want     string
	}{
		{"seats", func(cfg *launch.ProjectConfig) {
			cfg.Agents = append(cfg.Agents, launch.ProjectAgentConfig{Handle: "coder", Adapter: launch.ClaudeProvider, Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled})
		}, nil, "seats"},
		{"harness", func(cfg *launch.ProjectConfig) {
			cfg.Agents[0].Adapter = launch.CodexProvider
			cfg.Agents[0].Command[0] = "codex"
		}, nil, "harness"},
		{"models", func(cfg *launch.ProjectConfig) {
			cfg.Agents[0].Command = []string{"claude", "--model", "new-model-secret"}
		}, nil, "models"},
		{"flags", func(cfg *launch.ProjectConfig) {
			cfg.Agents[0].Env = map[string]string{"TOKEN": "new-environment-secret"}
		}, nil, "flags"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			project, state := launchCLIFixture(t, "collab")
			launchIsTerminal = func() bool { return true }
			launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
			_, _, approveErr := captureEnvOutput(t, func() error {
				return runLaunch([]string{"--session", "collab", "--launcher", launch.LauncherCommands})
			})
			if GetExitCode(approveErr) != ExitActionRequired || !strings.Contains(approveErr.Error(), "execute the emitted commands") {
				t.Fatalf("owner approval = exit %d, %v", GetExitCode(approveErr), approveErr)
			}

			configPath := filepath.Join(project, setupConfigPath)
			data, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := launch.ParseProjectConfig(configPath, data)
			if err != nil {
				t.Fatal(err)
			}
			test.mutate(&cfg)
			data, err = launch.MarshalProjectConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(configPath, data, 0o600); err != nil {
				t.Fatal(err)
			}
			beforeProject := snapshotLaunchTree(t, project)
			beforeState := snapshotLaunchTree(t, state)
			t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
			args := append([]string{"--session", "collab", "--resume-only", "--json"}, test.extraArg...)
			stdout, stderr, runErr := captureEnvOutput(t, func() error { return runLaunch(args) })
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

func TestAgentResumeLauncherAndProgramRefusals(t *testing.T) {
	t.Run("explicit approved backend is not a declaration change", func(t *testing.T) {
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
	})
	t.Run("installed program identity names programs", func(t *testing.T) {
		project, _ := launchCLIFixture(t, "collab")
		markResumeTestConversationReady(t, project)
		approveResumeTestPlan(t)
		launchAMQPath = func() string { return "/usr/bin/true" }
		t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
		stdout, _, runErr := captureEnvOutput(t, func() error {
			return runLaunch([]string{"--session", "collab", "--resume-only", "--json"})
		})
		var result launch.ReconcileResult
		if json.Unmarshal([]byte(stdout), &result) != nil || result.Reason != "untrusted_config_digest" ||
			len(result.TrustAreas) != 1 || result.TrustAreas[0] != "programs" || !strings.Contains(runErr.Error(), "installed programs changed (amq or a seat program)") {
			t.Fatalf("program refusal = %v, %s", runErr, stdout)
		}
	})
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

func markResumeTestConversationReady(t *testing.T, project string) {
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
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	record := launch.ConversationRecord{
		Version: launch.ConversationVersion, Handle: "claude", State: launch.CaptureReady, LaunchNonce: nativeID,
		Identity: launch.ConversationIdentity{Provider: launch.ClaudeProvider, ID: nativeID},
		ExecutionEvidence: &launch.ConversationExecutionEvidence{
			Backend: launch.LauncherCommands, Profile: launch.CommandsProfile().Identity(), Outcome: launch.OutcomeCreated,
			LaunchNonce: nativeID, ConversationID: nativeID,
		},
	}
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
