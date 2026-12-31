package launch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func resumeFactsRequest(project string) ReconcileRequest {
	return ReconcileRequest{
		ProjectRoot: project,
		Session:     "collab",
		Config: ProjectConfig{
			Schema: ProjectConfigSchema, DefaultSession: "collab",
			Agents: []ProjectAgentConfig{{
				Handle: "claude", Adapter: ClaudeProvider,
				Command: []string{"claude", "--model", "model-secret", "--flag-secret"},
				Env:     map[string]string{"TOKEN": "environment-secret"},
				Cwd:     "relative/path-secret",
			}},
		},
	}
}

func TestTrustFactsDoNotRetainDeclarationValues(t *testing.T) {
	facts := declarationTrustFacts(resumeFactsRequest(t.TempDir()).Config)
	data, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"model-secret", "flag-secret", "environment-secret", "path-secret"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("trust facts retain %q: %s", secret, data)
		}
	}
}

func TestChangedDeclarationAreasNamesChangedAreas(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*ReconcileRequest)
		want   string
	}{
		{"seats", func(r *ReconcileRequest) {
			r.Config.Agents = append(r.Config.Agents, ProjectAgentConfig{Handle: "coder", Adapter: ClaudeProvider, Command: []string{"claude"}})
		}, "seats"},
		{"harness", func(r *ReconcileRequest) {
			r.Config.Agents[0].Adapter = CodexProvider
			r.Config.Agents[0].Command[0] = "codex"
		}, "harness"},
		{"models", func(r *ReconcileRequest) { r.Config.Agents[0].Command[2] = "new-model-secret" }, "models"},
		{"models equals", func(r *ReconcileRequest) {
			r.Config.Agents[0].Command = append([]string{"claude", "--model=new-model-secret"}, r.Config.Agents[0].Command[3:]...)
		}, "models"},
		{"flags", func(r *ReconcileRequest) { r.Config.Agents[0].Env["TOKEN"] = "new-environment-secret" }, "flags"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := resumeFactsRequest(t.TempDir())
			store, err := OpenTrustStore(t.TempDir(), request.ProjectRoot)
			if err != nil {
				t.Fatal(err)
			}
			request.TrustStore = store
			facts := declarationTrustFacts(request.Config)
			if err := store.ReplaceWithFacts(TrustRecord{SemanticDigest: "sha256:" + strings.Repeat("a", 64)}, facts); err != nil {
				t.Fatal(err)
			}
			test.mutate(&request)
			areas := changedDeclarationAreas(request)
			if len(areas) != 1 || areas[0] != test.want {
				t.Fatalf("areas = %v, want %s", areas, test.want)
			}
			for _, secret := range []string{"model-secret", "flag-secret", "environment-secret", "path-secret", "new-model-secret", "new-environment-secret"} {
				if strings.Contains(strings.Join(areas, ","), secret) {
					t.Fatalf("areas retain %q: %v", secret, areas)
				}
			}
		})
	}
}

func TestChangedDeclarationAreasIgnoresExactMissingAndLegacyRecords(t *testing.T) {
	t.Run("exact", func(t *testing.T) {
		request := resumeFactsRequest(t.TempDir())
		store, err := OpenTrustStore(t.TempDir(), request.ProjectRoot)
		if err != nil {
			t.Fatal(err)
		}
		request.TrustStore = store
		facts := declarationTrustFacts(request.Config)
		if err := store.ReplaceWithFacts(TrustRecord{SemanticDigest: "sha256:" + strings.Repeat("a", 64)}, facts); err != nil {
			t.Fatal(err)
		}
		if areas := changedDeclarationAreas(request); len(areas) != 0 {
			t.Fatalf("exact declaration areas = %v", areas)
		}
		record, err := os.ReadFile(store.Path())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(record), "facts") {
			t.Fatalf("authority record contains facts: %s", record)
		}
	})
	t.Run("missing approval", func(t *testing.T) {
		request := resumeFactsRequest(t.TempDir())
		store, err := OpenTrustStore(t.TempDir(), request.ProjectRoot)
		if err != nil {
			t.Fatal(err)
		}
		request.TrustStore = store
		if areas := changedDeclarationAreas(request); len(areas) != 0 {
			t.Fatalf("missing approval areas = %v", areas)
		}
	})
	t.Run("older approval leaves stale facts unused", func(t *testing.T) {
		request := resumeFactsRequest(t.TempDir())
		store, err := OpenTrustStore(t.TempDir(), request.ProjectRoot)
		if err != nil {
			t.Fatal(err)
		}
		request.TrustStore = store
		facts := declarationTrustFacts(request.Config)
		if err := store.ReplaceWithFacts(TrustRecord{SemanticDigest: "sha256:" + strings.Repeat("a", 64)}, facts); err != nil {
			t.Fatal(err)
		}
		if err := store.Replace(TrustRecord{SemanticDigest: "sha256:" + strings.Repeat("b", 64)}); err != nil {
			t.Fatal(err)
		}
		request.Config.Agents[0].Command[2] = "changed-by-older-owner"
		if areas := changedDeclarationAreas(request); len(areas) != 0 {
			t.Fatalf("stale fact areas = %v", areas)
		}
	})
	t.Run("record without facts", func(t *testing.T) {
		request := resumeFactsRequest(t.TempDir())
		store, err := OpenTrustStore(t.TempDir(), request.ProjectRoot)
		if err != nil {
			t.Fatal(err)
		}
		request.TrustStore = store
		if err := store.Replace(TrustRecord{SemanticDigest: "sha256:" + strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
		request.Config.Agents[0].Command[2] = "changed"
		if areas := changedDeclarationAreas(request); len(areas) != 0 {
			t.Fatalf("legacy declaration areas = %v", areas)
		}
	})
}

// Review finding: an excluded seat made the owner approve a smaller team without fixing that seat.
func TestNamedSessionTrustRemedyRefusesExcludedSeat(t *testing.T) {
	request := ReconcileRequest{ProjectRoot: "/tmp/team project", Session: "collab", ResumeOnly: true}
	result := ReconcileResult{Agents: []AgentReconcileResult{
		{Handle: "claude", Reason: "untrusted_config_digest"},
		{Handle: "coder", Reason: "working_directory_unavailable"},
	}}
	want := "seat coder has working_directory_unavailable. Fix that seat before confirming a launch plan"
	if got := namedSessionTrustRemedy(request, result); got != want {
		t.Fatalf("remedy = %q, want %q", got, want)
	}
}

// Review finding: the remedy did not show which project folder to enter, or quote its path.
func TestNamedSessionTrustRemedyQuotesProjectPath(t *testing.T) {
	request := ReconcileRequest{ProjectRoot: "/tmp/team project", Session: "collab", ResumeOnly: true}
	result := ReconcileResult{Agents: []AgentReconcileResult{{Handle: "claude", Reason: "untrusted_config_digest"}}}
	want := "from an owner terminal, run: cd '/tmp/team project' && amq launch --session collab --resume-only"
	if got := namedSessionTrustRemedy(request, result); got != want {
		t.Fatalf("remedy = %q, want %q", got, want)
	}
}

// Review finding: the owner's --approve-pi cannot remove a declared pi --approve argument.
func TestNamedSessionTrustRemedyPiApprovalShowsSeatDetail(t *testing.T) {
	_, executable := testExecutable(t, PiProvider)
	agentDir := t.TempDir()
	t.Setenv(piAgentDirEnv, agentDir)
	backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
	request := reconcileFixture(t, backend)
	request.ResumeOnly = true
	request.Config.Agents[0].Adapter = PiProvider
	request.Config.Agents[0].Command = []string{"pi", "--approve"}
	request.Config.Agents[0].ResumePolicy = ResumeFresh
	pi := NewPiAdapter(executable)
	pi.probe = fakeCommandProbe{path: executable, outputs: map[string]string{"--version": "1.2.0", "--help": "--session-id"}}
	request.Adapters[PiProvider] = pi
	request.ApprovePi = true
	request.ConfirmTrust = nil
	request.Config.Agents = append(request.Config.Agents, ProjectAgentConfig{
		Handle: "coder", Adapter: ClaudeProvider, Command: []string{"claude"}, ResumePolicy: ResumeFresh,
	})
	if err := fsq.EnsureAgentDirs(request.Root.Base(), "coder"); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]bool{request.ProjectRoot: false})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := Reconcile(request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reason != "untrusted_config_digest" || len(result.Agents) != 2 || backend.creates != 0 {
		t.Fatalf("Pi refusal = %#v, creates %d", result, backend.creates)
	}
	want := "seat claude has pi_approval_requires_operator: pi --approve cannot approve project code, use operator --approve-pi. Fix that seat before confirming a launch plan"
	if result.Remedy != want {
		t.Fatalf("remedy = %q, want %q", result.Remedy, want)
	}
}
