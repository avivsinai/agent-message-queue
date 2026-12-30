package launch

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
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
	facts := declarationTrustFacts(resumeFactsRequest(t.TempDir()))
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

func TestCheckResumeDeclarationNamesChangedAreas(t *testing.T) {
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
			facts := declarationTrustFacts(request)
			if err := store.ReplaceWithFacts(TrustRecord{SemanticDigest: "sha256:" + strings.Repeat("a", 64)}, &facts); err != nil {
				t.Fatal(err)
			}
			test.mutate(&request)
			matched, result := CheckResumeDeclaration(request)
			if matched || result == nil || result.Reason != "untrusted_config_digest" || result.Detail != "declaration differs from approved plan: "+test.want {
				t.Fatalf("refusal = matched %v, %#v, want %s", matched, result, test.want)
			}
			if len(result.TrustAreas) != 1 || result.TrustAreas[0] != test.want {
				t.Fatalf("JSON areas = %v, want %s", result.TrustAreas, test.want)
			}
			for _, secret := range []string{"model-secret", "flag-secret", "environment-secret", "path-secret", "new-model-secret", "new-environment-secret"} {
				if strings.Contains(result.Detail, secret) {
					t.Fatalf("refusal retains %q: %s", secret, result.Detail)
				}
			}
		})
	}
}

func TestCheckResumeDeclarationExactMissingAndLegacyRecords(t *testing.T) {
	t.Run("exact", func(t *testing.T) {
		request := resumeFactsRequest(t.TempDir())
		store, err := OpenTrustStore(t.TempDir(), request.ProjectRoot)
		if err != nil {
			t.Fatal(err)
		}
		request.TrustStore = store
		facts := declarationTrustFacts(request)
		if err := store.ReplaceWithFacts(TrustRecord{SemanticDigest: "sha256:" + strings.Repeat("a", 64)}, &facts); err != nil {
			t.Fatal(err)
		}
		matched, result := CheckResumeDeclaration(request)
		if !matched || result != nil {
			t.Fatalf("exact declaration = matched %v, %#v", matched, result)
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
		matched, result := CheckResumeDeclaration(request)
		if matched || result == nil || result.Detail != "no owner-approved plan for this session" || len(result.TrustAreas) != 0 {
			t.Fatalf("missing approval = matched %v, %#v", matched, result)
		}
	})
	t.Run("older approval leaves stale facts unused", func(t *testing.T) {
		request := resumeFactsRequest(t.TempDir())
		store, err := OpenTrustStore(t.TempDir(), request.ProjectRoot)
		if err != nil {
			t.Fatal(err)
		}
		request.TrustStore = store
		facts := declarationTrustFacts(request)
		if err := store.ReplaceWithFacts(TrustRecord{SemanticDigest: "sha256:" + strings.Repeat("a", 64)}, &facts); err != nil {
			t.Fatal(err)
		}
		if err := store.Replace(TrustRecord{SemanticDigest: "sha256:" + strings.Repeat("b", 64)}); err != nil {
			t.Fatal(err)
		}
		request.Config.Agents[0].Command[2] = "changed-by-older-owner"
		matched, result := CheckResumeDeclaration(request)
		if matched || result != nil {
			t.Fatalf("stale facts = matched %v, %#v", matched, result)
		}
	})
	t.Run("legacy mismatch uses full digest path", func(t *testing.T) {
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
		matched, result := CheckResumeDeclaration(request)
		if matched || result != nil {
			t.Fatalf("legacy declaration = matched %v, %#v", matched, result)
		}
	})
}

func TestSeatReplaceTrustFactsUpdateWithoutValues(t *testing.T) {
	request := resumeFactsRequest(t.TempDir())
	before := declarationTrustFacts(request)
	request.Config.Agents[0].Command[2] = "replacement-model-secret"
	facts := seatReplaceTrustFacts(SeatReplaceRequest{ProjectRoot: request.ProjectRoot, Config: request.Config})
	if facts == nil || facts.Models["claude"] == before.Models["claude"] {
		t.Fatalf("seat replacement facts = %#v", facts)
	}
	data, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "replacement-model-secret") {
		t.Fatalf("seat replacement facts retain the model: %s", data)
	}
}
