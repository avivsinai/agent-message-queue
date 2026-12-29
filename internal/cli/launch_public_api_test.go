package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestPublicLaunchApplyReadsFullRequest(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	request := launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target: launchapi.TargetV1{
			ProjectRoot: project,
			SessionRoot: filepath.Join(project, defaultCoopRoot, "collab"),
			Session:     "collab",
		},
		Launcher: "commands",
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: []launchapi.ParticipantV1{{
			Handle: "operator", Runnable: false,
		}}},
	}
	prepared, err := launchapi.Prepare(context.Background(), request)
	if err != nil || prepared.Outcome != launchapi.PrepareOutcomeReady || len(prepared.RequiredActions) != 0 {
		t.Fatalf("Prepare = %#v, %v", prepared, err)
	}
	apply := launchapi.ApplyRequestV1{
		RequestVersion: launchapi.RequestVersionV1, Prepare: request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []launchapi.DecisionV1{},
	}
	data, err := json.Marshal(apply)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "apply.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, cliErr := captureEnvOutput(t, func() error { return runLaunch([]string{"--apply", path, "--json"}) })
	if cliErr != nil {
		t.Fatalf("CLI Apply: %v\n%s", cliErr, stdout)
	}
	var result launchapi.ApplyResultV1
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if result.Outcome != "provisioned_no_runnable" || result.SemanticDigest != result.TrustDigest || len(result.Roster.Desired) != 1 || result.Roster.Desired[0] != "operator" {
		t.Fatalf("CLI Apply result = %#v", result)
	}
}

func TestPublicLaunchPlanNeverAutoAuthorizesRequiredActions(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	provider := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(provider, []byte("#!/bin/sh\ncase \"$1\" in --version) echo '1.0.0 (Claude Code)' ;; --help) echo '--session-id --resume' ;; esac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	intent := launchapi.LaunchIntentV1{
		IntentVersion: launchapi.IntentVersionV1,
		Participants: []launchapi.ParticipantV1{{
			Handle: "claude", Runnable: true, Executable: provider,
			Cwd:          &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryAbsolute, Path: project},
			ResumePolicy: launchapi.ResumePolicyFresh,
			Execution: &launchapi.ExecutionOptionsV1{
				Wake: launchapi.WakeOptionsV1{Mode: launchapi.WakeDisabled, AuditReason: "test fixture"},
			},
		}},
	}
	data, err := launchapi.MarshalLaunchIntentV1(intent)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "intent.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sessionRoot := filepath.Join(project, defaultCoopRoot, "collab")
	before := strings.Join(snapshotTree(t, project), "\n")
	stdout, _, cliErr := captureEnvOutput(t, func() error { return runLaunch([]string{"--plan", path, "--json"}) })
	if GetExitCode(cliErr) != ExitActionRequired {
		t.Fatalf("plain --plan exit=%d err=%v\n%s", GetExitCode(cliErr), cliErr, stdout)
	}
	var result launchapi.PrepareResultV1
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if result.Outcome != launchapi.PrepareOutcomeActionRequired || len(result.RequiredActions) == 0 || result.RequiredActions[0].Kind != launchapi.RequiredActionTrustConfirmation {
		t.Fatalf("plain --plan result = %#v", result)
	}
	if after := strings.Join(snapshotTree(t, project), "\n"); after != before {
		t.Fatalf("action-required --plan changed the project tree\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if _, err := os.Stat(filepath.Join(sessionRoot, "meta", "launch", "binding.json")); !os.IsNotExist(err) {
		t.Fatalf("action-required --plan wrote a binding: %v", err)
	}
}

func TestPublicLaunchPlanAppliesWithEmptyDecisionsWhenReady(t *testing.T) {
	_, _ = launchCLIFixture(t, "collab")
	intent := launchapi.LaunchIntentV1{
		IntentVersion: launchapi.IntentVersionV1,
		Participants:  []launchapi.ParticipantV1{{Handle: "operator", Runnable: false}},
	}
	data, err := launchapi.MarshalLaunchIntentV1(intent)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "intent.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, cliErr := captureEnvOutput(t, func() error { return runLaunch([]string{"--plan", path, "--json"}) })
	if cliErr != nil {
		t.Fatalf("plain --plan: %v\n%s", cliErr, stdout)
	}
	var result launchapi.ApplyResultV1
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if result.Outcome != "provisioned_no_runnable" || result.SemanticDigest != result.TrustDigest || len(result.Roster.Desired) != 1 || result.Roster.Desired[0] != "operator" {
		t.Fatalf("plain --plan result = %#v", result)
	}
}

// #2699 head 42a0dcf0e (https://github.com/avivsinai/agent-message-queue/pull/2699/commits/42a0dcf0e3969c291d4544ba3c58155c446ddc1d)
// broke the documented two-step CLI flow by copying recovery into --plan without exposing it.
func TestPublicLaunchTwoStepApplyIgnoresDeclarationRecovery(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	path := filepath.Join(project, setupConfigPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var declaration map[string]any
	if err := json.Unmarshal(raw, &declaration); err != nil {
		t.Fatal(err)
	}
	declaration["recover_exited_seats"] = true
	raw, err = json.Marshal(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	intent := launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1,
		Participants: []launchapi.ParticipantV1{{Handle: "operator", Runnable: false}}}
	data, err := launchapi.MarshalLaunchIntentV1(intent)
	if err != nil {
		t.Fatal(err)
	}
	intentPath := filepath.Join(t.TempDir(), "intent.json")
	if err := os.WriteFile(intentPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, cliErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--plan", intentPath, "--prepare", "--json"})
	})
	if cliErr != nil {
		t.Fatalf("plain --plan --prepare: %v\n%s", cliErr, stdout)
	}
	var prepared launchapi.PrepareResultV1
	if err := json.Unmarshal([]byte(stdout), &prepared); err != nil {
		t.Fatal(err)
	}
	prepareRequest := launchapi.PrepareRequestV1{RequestVersion: launchapi.RequestVersionV1,
		Target: prepared.Preview.Target, Launcher: prepared.Preview.Backend, Intent: intent}
	apply := launchapi.ApplyRequestV1{RequestVersion: launchapi.RequestVersionV1, Prepare: prepareRequest,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []launchapi.DecisionV1{}}
	data, err = json.Marshal(apply)
	if err != nil {
		t.Fatal(err)
	}
	applyPath := filepath.Join(t.TempDir(), "apply.json")
	if err := os.WriteFile(applyPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, cliErr = captureEnvOutput(t, func() error { return runLaunch([]string{"--apply", applyPath, "--json"}) })
	if cliErr != nil {
		t.Fatalf("two-step Apply: %v\n%s", cliErr, stdout)
	}
	var result launchapi.ApplyResultV1
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.Outcome != "provisioned_no_runnable" {
		t.Fatalf("two-step Apply result = %#v, %v", result, err)
	}
}

func TestPublicLaunchRequestRunsPrepareApplyFromFullRequest(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	// Resolve macOS /var -> /private/var symlinks: openPrepareTarget requires
	// target.project_root to be canonical when base_root is set.
	resolvedProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	project = resolvedProject
	// Authorize a profile base root under the project's configured root so the
	// request's target.base_root flows through Prepare/Apply exactly as the
	// package path does (issue #648 item 1(b)).
	configuredRoot := filepath.Join(project, defaultCoopRoot)
	profileRoot := filepath.Join(configuredRoot, "profile-a")
	sessionRoot := filepath.Join(profileRoot, "collab")
	amqrc, err := json.Marshal(map[string]string{"root": configuredRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), append(amqrc, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	request := launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target: launchapi.TargetV1{
			ProjectRoot: project,
			BaseRoot:    profileRoot,
			SessionRoot: sessionRoot,
			Session:     "collab",
		},
		Launcher: "commands",
		CallerContext: map[string]string{
			"run_id": "run-42", "task_generation": "3",
		},
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: []launchapi.ParticipantV1{{
			Handle: "operator", Runnable: false,
		}}},
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "prepare.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	// The pre-existing session root under the configured root is the parent
	// base; the profile base root must be created fresh and leave the parent
	// untouched.
	parentSessionRoot := filepath.Join(configuredRoot, "collab")
	parentBefore := strings.Join(snapshotTree(t, parentSessionRoot), "\n")

	stdout, _, cliErr := captureEnvOutput(t, func() error { return runLaunch([]string{"--request", path, "--json"}) })
	if cliErr != nil {
		t.Fatalf("CLI --request: %v\n%s", cliErr, stdout)
	}
	var result launchapi.ApplyResultV1
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if result.Outcome != "provisioned_no_runnable" || result.SemanticDigest != result.TrustDigest || len(result.Roster.Desired) != 1 || result.Roster.Desired[0] != "operator" {
		t.Fatalf("CLI --request result = %#v", result)
	}
	// The session lands under the nested profile base root.
	if _, statErr := os.Stat(filepath.Join(sessionRoot, "agents", "operator")); statErr != nil {
		t.Fatalf("--request did not create the nested session: %v", statErr)
	}
	// The parent base root session is byte-for-byte unchanged.
	if after := strings.Join(snapshotTree(t, parentSessionRoot), "\n"); after != parentBefore {
		t.Fatalf("--request changed the parent session root\nbefore:\n%s\nafter:\n%s", parentBefore, after)
	}
}

// TestPublicLaunchRequestPrepareOnlyPerformsNoMutation covers issue #648 item
// 1(b) + review R3: --request combined with --prepare runs prepare-only, so a
// consumer can read the subject digest before Apply. The PrepareResultV1 is
// emitted and the nested session is NOT created (no mutation).
func TestPublicLaunchRequestPrepareOnlyPerformsNoMutation(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	resolvedProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	project = resolvedProject
	configuredRoot := filepath.Join(project, defaultCoopRoot)
	profileRoot := filepath.Join(configuredRoot, "profile-b")
	sessionRoot := filepath.Join(profileRoot, "collab")
	amqrc, err := json.Marshal(map[string]string{"root": configuredRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), append(amqrc, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	request := launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target: launchapi.TargetV1{
			ProjectRoot: project,
			BaseRoot:    profileRoot,
			SessionRoot: sessionRoot,
			Session:     "collab",
		},
		Launcher: "commands",
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: []launchapi.ParticipantV1{{
			Handle: "operator", Runnable: false,
		}}},
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "prepare.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, cliErr := captureEnvOutput(t, func() error { return runLaunch([]string{"--request", path, "--prepare", "--json"}) })
	if cliErr != nil {
		t.Fatalf("CLI --request --prepare: %v\n%s", cliErr, stdout)
	}
	var result launchapi.PrepareResultV1
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("--request --prepare must emit a PrepareResultV1: %v\n%s", err, stdout)
	}
	if result.Outcome != launchapi.PrepareOutcomeReady {
		t.Fatalf("--request --prepare outcome = %v, want %s", result.Outcome, launchapi.PrepareOutcomeReady)
	}
	if result.SubjectDigest == "" {
		t.Fatal("--request --prepare did not surface a subject digest")
	}
	// Prepare-only performs no mutation: the nested session is not created.
	if _, statErr := os.Stat(filepath.Join(sessionRoot, "agents", "operator")); !os.IsNotExist(statErr) {
		t.Fatalf("--request --prepare mutated the session root: %v", statErr)
	}
}

func TestPublicApplyFailureDetailIsStderrOnly(t *testing.T) {
	result := launchapi.ApplyResultV1{
		ResultVersion: launchapi.ResultVersionV1,
		Outcome:       "action_required",
		ReasonCode:    "backend_create_failed",
		FailureDetail: "create tmux session: pane exited before inspection",
	}
	encoded, err := launchapi.MarshalResultV1(result)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "pane exited") || strings.Contains(string(encoded), "failure_detail") {
		t.Fatalf("failure detail leaked into public JSON: %s", encoded)
	}
	_, stderr, err := captureEnvOutput(t, func() error { return publicApplyExit(result) })
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(stderr, result.FailureDetail) {
		t.Fatalf("exit=%d err=%v stderr=%q", GetExitCode(err), err, stderr)
	}
}

func TestPublicLaunchRequestRejectsPrepareRequestV1ThroughPlan(t *testing.T) {
	launchCLIFixture(t, "collab")
	// A full PrepareRequestV1 (with request_version) fed to --plan must still
	// reject with the unknown-field error the issue cites, confirming --request
	// is the path that owns the full request and --plan stays intent-only.
	request := launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target:         launchapi.TargetV1{ProjectRoot: "/tmp/project", SessionRoot: "/tmp/project/.agent-mail/collab", Session: "collab"},
		Launcher:       "commands",
		Intent:         launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: []launchapi.ParticipantV1{{Handle: "operator", Runnable: false}}},
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "prepare.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	err = runLaunch([]string{"--plan", path, "--prepare", "--json"})
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "request_version") {
		t.Fatalf("--plan on a PrepareRequestV1 error = %v (exit=%d), want usage mentioning request_version", err, GetExitCode(err))
	}
}

// publicTrustApply prepares a launch whose plan needs trust and writes the
// Apply request that trusts that exact subject.
func publicTrustApply(t *testing.T) (string, string, func() launchapi.PrepareResultV1) {
	t.Helper()
	project, _ := launchCLIFixture(t, "collab")
	provider := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(provider, []byte("#!/bin/sh\ncase \"$1\" in --version) echo '1.0.0 (Claude Code)' ;; --help) echo '--session-id <uuid> --resume [value]' ;; *) exit 1 ;; esac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	request := launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target:         launchapi.TargetV1{ProjectRoot: project, SessionRoot: filepath.Join(project, defaultCoopRoot, "collab"), Session: "collab"},
		Launcher:       "commands",
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: []launchapi.ParticipantV1{{
			Handle: "claude", Runnable: true, Executable: provider,
			Cwd:          &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryAbsolute, Path: project},
			ResumePolicy: launchapi.ResumePolicyFresh,
			Execution:    &launchapi.ExecutionOptionsV1{Wake: launchapi.WakeOptionsV1{Mode: launchapi.WakeDisabled, AuditReason: "test fixture"}},
		}}},
	}
	prepare := func() launchapi.PrepareResultV1 {
		t.Helper()
		prepared, err := launchapi.Prepare(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		return prepared
	}
	prepared := prepare()
	decisions := []launchapi.DecisionV1{}
	for _, action := range prepared.RequiredActions {
		decisions = append(decisions, launchapi.DecisionV1{ActionID: action.ActionID, Choice: launchapi.DecisionTrustExactSubject})
	}
	data, err := json.Marshal(launchapi.ApplyRequestV1{
		RequestVersion: launchapi.RequestVersionV1, Prepare: request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: decisions,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "apply.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return project, path, prepare
}

func needsTrust(prepared launchapi.PrepareResultV1) bool {
	return slices.ContainsFunc(prepared.RequiredActions, func(action launchapi.RequiredActionV1) bool {
		return action.Kind == launchapi.RequiredActionTrustConfirmation
	})
}

// Only the owner saves trust with a trust_exact_subject decision on --apply:
// an agent session gets exit 5 and nothing is written, and the owner terminal
// saves trust.
func TestPublicLaunchApplyTrustDecisionNeedsTheOwner(t *testing.T) {
	t.Run("agent session", func(t *testing.T) {
		project, path, prepare := publicTrustApply(t)
		if !needsTrust(prepare()) {
			t.Fatal("fixture plan does not need trust")
		}
		stateDir, err := launch.DefaultLaunchStateDir()
		if err != nil {
			t.Fatal(err)
		}
		projectBefore, stateBefore := snapshotTreeDigest(t, project), snapshotTreeDigest(t, stateDir)
		t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-session")
		stdout, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"--apply", path, "--json"}) })
		// Review finding on #3079: the refusal says that saving launch trust is what it refused.
		if GetExitCode(err) != ExitContextMismatch || !strings.HasPrefix(err.Error(), "saving launch trust: owner-proof writes require an unpinned owner terminal outside an agent session") || stdout != "" {
			t.Fatalf("agent --apply = exit %d, %v\n%s", GetExitCode(err), err, stdout)
		}
		if snapshotTreeDigest(t, project) != projectBefore || snapshotTreeDigest(t, stateDir) != stateBefore {
			t.Fatal("refused --apply wrote files")
		}
	})

	t.Run("owner terminal", func(t *testing.T) {
		setOptionalEnv(t, envMe, "", false) // The owner terminal has no seat pin.
		_, path, prepare := publicTrustApply(t)
		stdout, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"--apply", path, "--json"}) })
		if GetExitCode(err) == ExitContextMismatch {
			t.Fatalf("owner --apply refused: %v\n%s", err, stdout)
		}
		if needsTrust(prepare()) {
			t.Fatalf("owner --apply did not save trust: %v\n%s", err, stdout)
		}
	})
}

// The owner check applies only to a trust decision: an agent session still
// applies a plan that needs no trust.
func TestPublicLaunchApplyWithoutTrustDecisionRunsInAgentSession(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	request := launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target:         launchapi.TargetV1{ProjectRoot: project, SessionRoot: filepath.Join(project, defaultCoopRoot, "collab"), Session: "collab"},
		Launcher:       "commands",
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: []launchapi.ParticipantV1{{
			Handle: "operator", Runnable: false,
		}}},
	}
	prepared, err := launchapi.Prepare(context.Background(), request)
	if err != nil || len(prepared.RequiredActions) != 0 {
		t.Fatalf("Prepare = %#v, %v", prepared, err)
	}
	data, err := json.Marshal(launchapi.ApplyRequestV1{
		RequestVersion: launchapi.RequestVersionV1, Prepare: request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []launchapi.DecisionV1{},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "apply.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-session")
	stdout, _, cliErr := captureEnvOutput(t, func() error { return runLaunch([]string{"--apply", path, "--json"}) })
	var result launchapi.ApplyResultV1
	if cliErr != nil || json.Unmarshal([]byte(stdout), &result) != nil || result.Outcome != "provisioned_no_runnable" {
		t.Fatalf("agent --apply without trust = %v\n%s", cliErr, stdout)
	}
}
