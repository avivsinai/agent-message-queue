package launch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPiApprovalOptInFreshResumeAndTrustDigest(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
	agentDir := filepath.Join(t.TempDir(), "agent")
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	adapter := NewPiAdapter(executable)
	var logs []string
	adapter.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	request := planRequest(project, PiProvider)
	plain, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(plain.Argv, "--approve") {
		t.Fatalf("default argv = %v", plain.Argv)
	}
	if _, err := os.Stat(agentDir); !os.IsNotExist(err) {
		t.Fatalf("default planning read or created the agent directory: %v", err)
	}

	request.ApprovePi = true
	fresh, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(fresh.Argv, "--approve") {
		t.Fatalf("opt-in fresh argv = %v", fresh.Argv)
	}
	plainDigest, err := (Plan{Version: PlanVersion, Agents: []AgentPlan{plain}}).TrustSemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	approvedDigest, err := (Plan{Version: PlanVersion, Agents: []AgentPlan{fresh}}).TrustSemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	if plainDigest == approvedDigest {
		t.Fatal("pi approval did not change the trust digest")
	}
	resumed, err := adapter.PlanResume(ResumeRequest{PlanRequest: request, Conversation: ConversationIdentity{Provider: PiProvider, ID: testConversationID}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(resumed.Argv, "--approve") {
		t.Fatalf("opt-in resume argv = %v", resumed.Argv)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "trust.json")); !os.IsNotExist(err) {
		t.Fatalf("planning created trust state: %v", err)
	}
	if len(logs) != 2 {
		t.Fatalf("approval decision logs = %d, want fresh and resume", len(logs))
	}
	for _, line := range logs {
		if !strings.Contains(line, project) || !strings.Contains(line, "seat pi") {
			t.Fatalf("approval decision log lacks folder or seat: %q", line)
		}
	}
}

func TestPiApprovalRespectsNearestSavedDecision(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
	parent := filepath.Dir(project)
	for _, test := range []struct {
		name     string
		entries  map[string]any
		approved bool
	}{
		{name: "cwd denial", entries: map[string]any{project: false}},
		{name: "parent denial", entries: map[string]any{parent: false}},
		{name: "nearest approval", entries: map[string]any{parent: false, project: true}, approved: true},
		{name: "null inherits parent denial", entries: map[string]any{parent: false, project: nil}},
		{name: "unrelated denial", entries: map[string]any{filepath.Join(parent, "other"): false}, approved: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			agentDir := t.TempDir()
			data, err := json.Marshal(test.entries)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PI_CODING_AGENT_DIR", agentDir)
			adapter := NewPiAdapter(executable)
			var logs []string
			adapter.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
			request := planRequest(project, PiProvider)
			request.ApprovePi = true
			plan, err := adapter.PlanFresh(request)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(plan.Argv, "--approve"); got != test.approved {
				t.Fatalf("--approve present = %t, want %t; argv=%v", got, test.approved, plan.Argv)
			}
			if len(logs) != 1 {
				t.Fatalf("decision logs = %v", logs)
			}
			if !test.approved && !strings.Contains(logs[0], "nearest trust entry is false") {
				t.Fatalf("denial log = %q", logs[0])
			}
		})
	}
}

func TestPiApprovalUnreadableTrustStoreFailsClosed(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
	for _, test := range []struct {
		name  string
		setup func(*testing.T, string)
	}{
		{name: "malformed JSON", setup: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "trust.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "non-boolean decision", setup: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "trust.json"), []byte(`{"`+project+`":"false"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "read error", setup: func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "trust.json"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "null store", setup: func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "trust.json"), []byte("null"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			agentDir := t.TempDir()
			test.setup(t, agentDir)
			t.Setenv("PI_CODING_AGENT_DIR", agentDir)
			request := planRequest(project, PiProvider)
			request.ApprovePi = true
			if _, err := NewPiAdapter(executable).PlanFresh(request); err == nil || !strings.Contains(err.Error(), "read pi project trust") {
				t.Fatalf("PlanFresh error = %v, want closed trust failure", err)
			}
		})
	}
}

func TestPiCommittedConfigCannotApproveProject(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
	err := NewPiAdapter(executable).ValidateCommittedConfig(CommittedConfigRequest{ProjectRoot: project, Cwd: project, Args: []string{"--approve"}})
	if err == nil {
		t.Fatal("committed pi config supplied --approve")
	}
}
