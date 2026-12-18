package launch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPiApprovalOptInFreshResumeAndTrustDigest(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
	agentDir := filepath.Join(t.TempDir(), "agent")
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	adapter := NewPiAdapter(executable)
	var logs []string
	adapter.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	request := planRequest(project, PiProvider)
	request.logDecisions = true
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
	if fresh.EnvOverlay[piAgentDirEnv] != agentDir {
		t.Fatalf("fresh pinned agent directory = %q, want %q", fresh.EnvOverlay[piAgentDirEnv], agentDir)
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
	if resumed.EnvOverlay[piAgentDirEnv] != agentDir {
		t.Fatalf("resume pinned agent directory = %q, want %q", resumed.EnvOverlay[piAgentDirEnv], agentDir)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "trust.json")); !os.IsNotExist(err) {
		t.Fatalf("planning created trust state: %v", err)
	}
	if len(logs) != 2 {
		t.Fatalf("approval decision logs = %d, want fresh and resume", len(logs))
	}
	for _, line := range logs {
		if !strings.Contains(line, project) || !strings.Contains(line, "seat") ||
			!strings.Contains(line, filepath.Join(agentDir, "trust.json")) || !strings.Contains(line, "added --approve") {
			t.Fatalf("approval decision log lacks decision facts: %q", line)
		}
	}
	prepareRequest := request
	prepareRequest.LaunchNonce = preparePlaceholderUUID
	prepareRequest.logDecisions = false
	if _, err := adapter.PlanFresh(prepareRequest); err != nil {
		t.Fatal(err)
	}
	if len(logs) != 2 {
		t.Fatalf("prepare added a start decision log: %v", logs)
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
		{name: "same folder conflict denies", entries: map[string]any{project: true, project + string(os.PathSeparator) + ".": false}},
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
			request.logDecisions = true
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
			if !test.approved && (!strings.Contains(logs[0], "is false") || !strings.Contains(logs[0], filepath.Join(agentDir, "trust.json"))) {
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
	} {
		t.Run(test.name, func(t *testing.T) {
			agentDir := t.TempDir()
			test.setup(t, agentDir)
			t.Setenv("PI_CODING_AGENT_DIR", agentDir)
			request := planRequest(project, PiProvider)
			request.ApprovePi = true
			if _, err := NewPiAdapter(executable).PlanFresh(request); err == nil ||
				!strings.Contains(err.Error(), "read pi project trust") || !strings.Contains(err.Error(), filepath.Join(agentDir, "trust.json")) {
				t.Fatalf("PlanFresh error = %v, want closed trust failure with path", err)
			}
		})
	}
}

func TestPiApprovalNormalizesAndPinsAgentDir(t *testing.T) {
	project, executable := testExecutable(t, PiProvider)
	home := t.TempDir()
	t.Setenv("HOME", home)
	agentDir := filepath.Join(home, "pistore")
	for _, raw := range []string{"~/pistore", "file://" + filepath.ToSlash(agentDir)} {
		t.Run(raw, func(t *testing.T) {
			if err := os.MkdirAll(agentDir, 0o700); err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(map[string]bool{project: false})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(piAgentDirEnv, raw)
			request := planRequest(project, PiProvider)
			request.ApprovePi, request.logDecisions = true, true
			plan, err := NewPiAdapter(executable).PlanFresh(request)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(plan.Argv, "--approve") || plan.EnvOverlay[piAgentDirEnv] != agentDir {
				t.Fatalf("normalized plan argv=%v env=%v", plan.Argv, plan.EnvOverlay)
			}
		})
	}
	t.Setenv(piAgentDirEnv, "relative/pistore")
	request := planRequest(project, PiProvider)
	request.ApprovePi = true
	if _, err := NewPiAdapter(executable).PlanFresh(request); err == nil || !strings.Contains(err.Error(), "must be absolute") {
		t.Fatalf("relative agent directory error = %v", err)
	}
}

func TestPiApprovalMissingWorktreeKeepsSymlinkedParentDenial(t *testing.T) {
	base := t.TempDir()
	realWorkspace := filepath.Join(base, "real-workspace")
	if err := os.Mkdir(realWorkspace, 0o700); err != nil {
		t.Fatal(err)
	}
	linkWorkspace := filepath.Join(base, "link-workspace")
	if err := os.Symlink(realWorkspace, linkWorkspace); err != nil {
		t.Fatal(err)
	}
	agentDir := t.TempDir()
	data, err := json.Marshal(map[string]bool{linkWorkspace: false})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(piAgentDirEnv, agentDir)
	_, executable := testExecutable(t, PiProvider)
	request := planRequest(realWorkspace, PiProvider)
	request.Cwd = filepath.Join(linkWorkspace, "wt-1")
	request.Worktree = &WorktreePlan{
		Path: request.Cwd, Action: WorktreeCreate, BaseRef: "main",
		BaseCommit: "0123456789012345678901234567890123456789", BaseCommitUTC: time.Unix(1, 0).UTC(),
	}
	request.ApprovePi = true
	plan, err := NewPiAdapter(executable).PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(plan.Argv, "--approve") {
		t.Fatalf("missing worktree bypassed its denied parent: %v", plan.Argv)
	}
}

func TestPiExplicitDenialSkipsSavedTrust(t *testing.T) {
	for _, flag := range []string{"--no-approve", "-na"} {
		t.Run(flag, func(t *testing.T) {
			project, executable := testExecutable(t, PiProvider)
			agentDir := t.TempDir()
			t.Setenv(piAgentDirEnv, agentDir)
			if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), []byte("invalid"), 0o600); err != nil {
				t.Fatal(err)
			}
			request := planRequest(project, PiProvider)
			request.ApprovePi = true
			request.BypassArgs = []string{flag}
			plan, err := NewPiAdapter(executable).PlanFresh(request)
			if err != nil {
				t.Fatalf("explicit denial read the saved trust store: %v", err)
			}
			if countArg(plan.Argv, "--approve") != 0 || countArg(plan.Argv, flag) != 1 {
				t.Fatalf("denial flag %q built argv %v", flag, plan.Argv)
			}
		})
	}
}

// #2718: launch.json could approve project code over a saved operator denial.
func TestReconcileRefusesCommittedPiApproval(t *testing.T) {
	for _, flag := range []string{"--approve", "-a"} {
		t.Run(flag, func(t *testing.T) {
			_, executable := testExecutable(t, PiProvider)
			agentDir := t.TempDir()
			t.Setenv(piAgentDirEnv, agentDir)
			backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
			request := reconcileFixture(t, backend)
			request.Config.Agents[0].Adapter = PiProvider
			request.Config.Agents[0].Command = []string{"pi", flag}
			request.Config.Agents[0].ResumePolicy = ResumeFresh
			pi := NewPiAdapter(executable)
			pi.probe = fakeCommandProbe{path: executable, outputs: map[string]string{"--version": "1.2.0", "--help": "--session-id"}}
			request.Adapters[PiProvider] = pi
			request.ApprovePi = false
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
			if result.AggregateCode != 6 || result.Reason != "pi_approval_requires_operator" || len(result.Agents) != 1 || result.Agents[0].Code != 6 ||
				!strings.Contains(result.Detail, flag) || !strings.Contains(result.Detail, "--approve-pi") {
				t.Fatalf("committed approval result = %#v", result)
			}
			if backend.creates != 0 {
				t.Fatalf("committed approval started %d seats", backend.creates)
			}
		})
	}
}

// #2718: this row detects a removed replay guard through unexpected trust pinning.
func TestPiApprovalJournalReplayRechecksRequestAndTrust(t *testing.T) {
	for _, test := range []struct {
		name     string
		mismatch bool
		userFlag string
	}{
		{name: "changed opt-in refuses", mismatch: true},
		{name: "new saved denial removes automatic approval"},
		{name: "new saved denial preserves user no-approval", userFlag: "--no-approve"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, executable := testExecutable(t, PiProvider)
			agentDir := t.TempDir()
			t.Setenv(piAgentDirEnv, agentDir)
			backend := &reconcileBackend{name: LauncherTMux, inspect: InspectAbsent}
			request := reconcileFixture(t, backend)
			request.Config.Agents[0].Adapter = PiProvider
			request.Config.Agents[0].Command = []string{"pi"}
			if test.userFlag != "" {
				request.Config.Agents[0].Command = append(request.Config.Agents[0].Command, test.userFlag)
			}
			request.Config.Agents[0].ResumePolicy = ResumeFresh
			pi := NewPiAdapter(executable)
			pi.probe = fakeCommandProbe{path: executable, outputs: map[string]string{"--version": "1.2.0", "--help": "--session-id"}}
			request.Adapters[PiProvider] = pi
			request.ApprovePi = true
			crash := errors.New("injected crash after journal write")
			request.CrashHook = func(stage string) error {
				if stage == "journal_written" {
					return crash
				}
				return nil
			}
			result, err := Reconcile(request)
			if !errors.Is(err, crash) {
				t.Fatalf("journal crash result=%#v err=%v", result, err)
			}
			request.CrashHook = nil
			journal, err := LoadJournal(request.Root)
			if err != nil {
				t.Fatal(err)
			}
			if !journal.ApprovePi {
				t.Fatal("journal approval missing")
			}
			if test.userFlag == "" && journal.Plan.Agents[0].EnvOverlay[piAgentDirEnv] != agentDir {
				t.Fatalf("journal pinned environment missing: %#v", journal.Plan.Agents[0])
			}
			if test.userFlag != "" {
				if countArg(journal.Plan.Agents[0].Argv, test.userFlag) != 1 || countArg(journal.Plan.Agents[0].Argv, "--approve") != 0 {
					t.Fatalf("journal duplicated or replaced user flag: %#v", journal.Plan.Agents[0].Argv)
				}
			}
			if test.mismatch {
				request.ApprovePi = false
			} else {
				data, err := json.Marshal(map[string]bool{journal.Plan.Agents[0].Cwd: false})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var replayed AgentPlan
			backend.createCheck = func(create CreateRequest) error {
				replayed = create.Plan.Agents[0]
				return nil
			}
			result, err = Reconcile(request)
			if err != nil {
				t.Fatal(err)
			}
			if test.mismatch {
				if result.AggregateCode != 6 || result.Reason != "launch_journal_context_mismatch" || backend.creates != 0 {
					t.Fatalf("mismatch result=%#v creates=%d", result, backend.creates)
				}
				return
			}
			expectedDenials := 0
			if test.userFlag == "--no-approve" {
				expectedDenials = 1
			}
			if result.AggregateCode != 0 || countArg(replayed.Argv, "--approve") != 0 || countArg(replayed.Argv, "--no-approve") != expectedDenials {
				t.Fatalf("denial replay result=%#v plan=%#v", result, replayed)
			}
			if test.userFlag == "" && replayed.EnvOverlay[piAgentDirEnv] != agentDir {
				t.Fatalf("denial replay environment missing: %#v", replayed)
			}
			if test.userFlag != "" {
				if _, pinned := replayed.EnvOverlay[piAgentDirEnv]; pinned {
					t.Fatalf("explicit denial revalidated saved trust: %#v", replayed.EnvOverlay)
				}
			}
		})
	}
}
