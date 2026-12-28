package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

type teamNewCommandFixture struct {
	teamCreateTestEnv
	repository board.TeamRepository
	resolve    func(context.Context, string, string) (board.Store, board.Env, board.Snapshot, error)
}

func newTeamNewCommandFixture(t *testing.T, lead, coder string) teamNewCommandFixture {
	t.Helper()
	installTeamNewFakeProviders(t)
	fixture := newTeamCreateTestEnvWithMode(t, "")
	writeTeamNewHostID(t)
	for _, args := range [][]string{{"init", "-q", fixture.project}, {"-C", fixture.project, "-c", "user.email=a@b", "-c", "user.name=a", "-c", "maintenance.auto=false", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	repository := board.TeamRepository{Name: "alpha", ProjectRoot: fixture.project, Base: "HEAD", Harness: "claude",
		Models: map[string]string{"lead": "claude-opus-5-5", "standard": "model-coder"},
		HarnessModels: map[string]map[string]string{
			"claude": {"opus": "claude-opus-5-5"}, "codex": {"gpt": "gpt-5.5"},
			"pi": {"gpt": "openai/gpt-5.5:high"}, "agy": {"pro": "gemini-3-pro"},
		}, LauncherPreference: []string{"tmux", "commands"}}
	rawConfig, err := json.Marshal(map[string]any{"team": map[string]any{"roots": []board.TeamRepository{repository}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".amq", "board.json"), rawConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	models := map[string]string{"claude": "claude-opus-5-5", "codex": "gpt-5.5", "pi": "openai/gpt-5.5:high", "agy": "gemini-3-pro"}
	var defaultsOutput bytes.Buffer
	if err := runTeamDefaults([]string{"--lead", lead + ":" + models[lead], "--coders", "1:" + coder + ":" + models[coder], "--launcher", "tmux"}, &defaultsOutput); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(filepath.Dir(self), "amq")
	// TestMain clears AMQ_MANAGED_SESSION in every test process, the fake
	// included, so the script hands it on under a test name for the log.
	script := "#!/bin/sh\nexport AMQ_TEST_MANAGED_SESSION=\"${AMQ_MANAGED_SESSION-}\"\nexec " + shellTestQuote(self) + " -test.run=^TestTeamCreateFakeCommand$ -- \"$@\"\n"
	if err := os.WriteFile(sibling, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(sibling) })
	previousVersion := version
	version = "test-version"
	t.Cleanup(func() { version = previousVersion })
	resolve := func(context.Context, string, string) (board.Store, board.Env, board.Snapshot, error) {
		return fixture.store, fixture.env, fixture.state, nil
	}
	return teamNewCommandFixture{teamCreateTestEnv: fixture, repository: repository, resolve: resolve}
}

func quietTeamNewHooks(t *testing.T) teamNewHooks {
	t.Helper()
	hooks := defaultTeamNewHooks()
	hooks.questions = func(*teamNewInput, io.Writer, []board.TeamRepository, board.TeamRepository) (teamDefaults, error) {
		return teamDefaults{}, errors.New("unexpected defaults questions")
	}
	hooks.refresh = func(context.Context) int { return 0 }
	hooks.protect = func() func() { return func() {} }
	hooks.now = func() time.Time { return time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) }
	hooks.saveDefaults = func(string, teamDefaults) error { return errors.New("unexpected defaults write") }
	return hooks
}

func completeTeamNewResult(preview teamNewPreview) board.AnswerResult {
	return board.AnswerResult{ActionID: preview.ActionID, Session: preview.Request.Name,
		Recipient: preview.Request.Name + "-lead", Thread: "thread-" + preview.Request.Name, Outcome: "done"}
}

func fakeTeamNewCommittedApply(plan teamCreatePlan, calls *int) func(context.Context, launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
	return func(_ context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		*calls++
		handles := make([]string, 0, len(plan.Fleet.Agents))
		for _, agent := range plan.Fleet.Agents {
			handles = append(handles, agent.Handle)
		}
		return launchapi.ApplyResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			Outcome: "applied", Disposition: launchapi.MutationDispositionCommittedV1, SubjectDigest: request.SubjectDigest,
			Backend: plan.Launcher, BindingGeneration: "generation", Roster: teamTestRoster(handles, handles)}, nil
	}
}

func TestTeamNewRealPrepareMatchesAcrossSetupAndSubmit(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	defaultsPath, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(defaultsPath)
	if err != nil || !found {
		t.Fatal(err)
	}
	request, err := teamNewRequest(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, defaults, true, fixture.repository)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := loadConfig(fixture.project)
	preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, fixture.repository, fixture.answer.ActionID, launchapi.PrepareDetailed)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(preview.Request)
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(payload)}
	if _, found, err := fixture.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve found=%t err=%v", found, err)
	}
	applyCalls := 0
	operations := newTeamTestOperations(t, fixture.base, false, &applyCalls)
	operations.expectedTrust = &preview.Expected
	operations.confirmedTrust = true
	operations.prepareDetailed = launchapi.PrepareDetailed
	operations.apply = fakeTeamNewCommittedApply(preview.Plan, &applyCalls)
	result := continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, q, preview.Plan, operations)
	if result.Reason != "" || result.Indeterminate || result.ID == "" || applyCalls != 1 {
		t.Fatalf("real Prepare creation result = %+v, apply calls = %d", result, applyCalls)
	}
}

func TestTeamNewRealSubmitRefusesBinaryDriftBeforeApply(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	defaultsPath, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(defaultsPath)
	if err != nil || !found {
		t.Fatal(err)
	}
	request, err := teamNewRequest(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, defaults, true, fixture.repository)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := loadConfig(fixture.project)
	preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, fixture.repository, fixture.answer.ActionID, launchapi.PrepareDetailed)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(preview.Request)
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(payload)}
	if _, found, err := fixture.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve found=%t err=%v", found, err)
	}
	if err := teamSaveProgress(fixture.store, q, board.OwnerActionPending, board.OwnerActionPending, board.AnswerResult{ActionID: q.ActionID}, preview.Plan); err != nil {
		t.Fatal(err)
	}
	executable := preview.Seats[0].Executable
	info, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, append(raw, []byte("# changed after preview\n")...), 0o700); err != nil {
		t.Fatal(err)
	}
	applyCalls := 0
	result := submitTeamNewActionWithApply(t.Context(), fixture.store, fixture.env, preview, q, fakeTeamNewCommittedApply(preview.Plan, &applyCalls))
	if !strings.Contains(result.Reason, "executable identity") || !strings.Contains(result.Reason, q.ActionID) || applyCalls != 0 {
		t.Fatalf("real submit drift result = %+v, apply calls = %d", result, applyCalls)
	}
	if err := os.WriteFile(executable, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(executable, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	resumed, err := previewSavedTeamCreate(t.Context(), fixture.store, fixture.env, q.ActionID, teamNewDefaultMission, launchapi.PrepareDetailed)
	if err != nil {
		t.Fatal(err)
	}
	// This fixture models a fresh terminal confirmation after repairing the
	// executable; it does not carry a choice on the saved pre-choice action.
	resumed.confirmedTrust = true
	result = submitTeamNewActionWithApply(t.Context(), fixture.store, fixture.env, resumed, q, fakeTeamNewCommittedApply(resumed.Plan, &applyCalls))
	if result.Reason != "" || result.Indeterminate || result.ID == "" || applyCalls != 1 {
		t.Fatalf("remedy result = %+v, apply calls = %d", result, applyCalls)
	}
	declaration := resumed.Plan.FleetData
	for _, flag := range []string{"--dangerously-skip-permissions", "--dangerously-bypass-approvals-and-sandbox", "--yolo", "--approve", "--force"} {
		if strings.Contains(string(declaration), flag) {
			t.Fatalf("team declaration contains approval bypass %s: %s", flag, declaration)
		}
	}
}

func TestTeamNewEngineAppliesThePreviewedTrust(t *testing.T) {
	fixture, repository, request := teamNewPreviewFixture(t)
	cfg, _ := loadConfig(fixture.project)
	prepare := func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepared, detailed, err := fakeTeamNewPrepare(fixture.project)(ctx, request)
		prepared.RequiredActions = []launchapi.RequiredActionV1{{ActionID: "sha256:" + strings.Repeat("1", 64),
			Kind: launchapi.RequiredActionTrustConfirmation, AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject}}}
		return prepared, detailed, err
	}
	preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, repository, fixture.answer.ActionID, prepare)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(preview.Request)
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(payload)}
	if _, found, err := fixture.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve found=%t err=%v", found, err)
	}
	applyCalls := 0
	operations := newTeamTestOperations(t, fixture.base, false, &applyCalls)
	operations.apply = fakeTeamNewCommittedApply(preview.Plan, &applyCalls)
	operations.expectedTrust = &preview.Expected
	operations.confirmedTrust = true
	operations.prepareDetailed = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepared, detailed, err := prepare(ctx, request)
		if prepared.PlanDigest != preview.PlanDigest {
			t.Fatalf("fresh Prepare digest = %q, preview = %q", prepared.PlanDigest, preview.PlanDigest)
		}
		return prepared, detailed, err
	}
	var missionDeadline time.Time
	operations.exec = func(ctx context.Context, pinned board.Env, dir string, argv []string, stdin io.Reader) ([]byte, error) {
		missionDeadline, _ = ctx.Deadline()
		return execPinnedOwnerAMQ(ctx, pinned, dir, argv, stdin)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	parentDeadline, _ := ctx.Deadline()
	result := continueTeamCreate(ctx, fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, q, preview.Plan, operations)
	if result.Reason != "" || result.Indeterminate || result.ID == "" || applyCalls != 1 || missionDeadline.IsZero() || missionDeadline.After(parentDeadline) {
		t.Fatalf("creation result = %+v, apply calls = %d, mission deadline = %s, parent = %s", result, applyCalls, missionDeadline, parentDeadline)
	}
}

func TestTeamNewZeroFlagsOneEnterSubmitsExactPreview(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	t.Chdir(fixture.project)
	hooks := quietTeamNewHooks(t)
	confirms, refreshes, protects, submits := 0, 0, 0, 0
	hooks.confirm = func(input *teamNewInput, _ io.Writer) (bool, error) {
		confirms++
		if !input.trustConfirmation || input.trustSession != "alpha" {
			t.Errorf("confirmation trust = %t for %q", input.trustConfirmation, input.trustSession)
		}
		return true, nil
	}
	hooks.refresh = func(ctx context.Context) int {
		refreshes++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("refresh has no deadline")
		}
		return 0
	}
	hooks.protect = func() func() { protects++; return func() {} }
	hooks.submit = func(_ context.Context, _ board.Store, _ board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
		submits++
		if protects != 0 {
			t.Fatal("signals were protected before launch commit")
		}
		if preview.PlanDigest == "" || preview.Expected.PlanDigest != preview.PlanDigest || q.ActionID != preview.ActionID {
			t.Fatalf("submitted preview = %+v, request = %+v", preview, q)
		}
		var request board.TeamCreateRequest
		if err := json.Unmarshal([]byte(q.Payload), &request); err != nil || request.Mission != teamNewDefaultMission {
			t.Fatalf("submitted request = %+v, err=%v", request, err)
		}
		preview.afterCommit()
		return completeTeamNewResult(preview)
	}
	var stdout bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, strings.NewReader("\n"), &stdout, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
	if confirms != 1 || refreshes != 1 || protects != 1 || submits != 1 || !strings.Contains(stdout.String(), "Team alpha launched") || !strings.Contains(stdout.String(), "Ctrl-C and SIGHUP are ignored until 2030-01-02") {
		t.Fatalf("calls=%d/%d/%d/%d output=%q", confirms, refreshes, protects, submits, stdout.String())
	}
}

func TestTeamNewOneEnterCreatesTeam(t *testing.T) {
	for _, provider := range []string{"claude"} {
		t.Run(provider, func(t *testing.T) {
			fixture := newTeamNewCommandFixture(t, provider, provider)
			t.Chdir(fixture.project)
			if err := fixture.store.Commit(t.Context(), board.Acquisition{ProjectID: fixture.state.ProjectID, Input: fixture.state.Input}); err != nil {
				t.Fatal(err)
			}
			hooks := quietTeamNewHooks(t)
			confirms, applyCalls, protects := 0, 0, 0
			hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { confirms++; return true, nil }
			hooks.protect = func() func() { protects++; return func() {} }
			var submitted board.AnswerRequest
			hooks.submit = func(ctx context.Context, store board.Store, env board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
				submitted = q
				apply := fakeTeamNewCommittedApply(preview.Plan, &applyCalls)
				return submitTeamNewActionWithApply(ctx, store, env, preview, q, func(ctx context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
					for _, participant := range request.Prepare.Intent.Participants {
						if participant.Runnable && filepath.Base(participant.Executable) != provider {
							t.Fatalf("participant %s executable = %q, want %s", participant.Handle, participant.Executable, provider)
						}
					}
					return apply(ctx, request)
				})
			}
			var stdout bytes.Buffer
			if err := runTeamNewWithHooks(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, strings.NewReader("\n"), &stdout, fixture.resolve, hooks); err != nil {
				t.Fatal(err)
			}
			if confirms != 1 || applyCalls != 1 || protects != 1 || !strings.Contains(stdout.String(), "Launch committed.") || !strings.Contains(stdout.String(), "Team alpha launched") {
				t.Fatalf("confirms=%d applies=%d protects=%d output=%q", confirms, applyCalls, protects, stdout.String())
			}
			record, found, err := fixture.store.LookupOwnerAction(submitted)
			if err != nil || !found || record.State != teamComplete || !record.Terminal {
				t.Fatalf("completed action: found=%t state=%q terminal=%t err=%v", found, record.State, record.Terminal, err)
			}
		})
	}
}

func TestTeamNewLaunchChoiceReachesSubmit(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	t.Chdir(fixture.project)
	q := reserveTeamNewAction(t, fixture, teamNewDefaultMission)
	hooks := quietTeamNewHooks(t)
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return true, nil }
	hooks.submit = func(_ context.Context, _ board.Store, _ board.Env, preview teamNewPreview, submitted board.AnswerRequest) board.AnswerResult {
		if submitted.Item != "stale" || submitted.Option != "fresh_once" {
			t.Fatalf("submitted choice = %q=%q", submitted.Item, submitted.Option)
		}
		return completeTeamNewResult(preview)
	}
	options := teamNewOptions{actionID: q.ActionID, coders: -1, mission: teamNewDefaultMission,
		choices: teamNewChoiceList{"stale=fresh_once"}}
	if err := runTeamNewWithHooks(options, strings.NewReader("\n"), &bytes.Buffer{}, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
}

func TestTeamNewMissionStdinReachesSubmittedRequest(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	t.Chdir(fixture.project)
	hooks := quietTeamNewHooks(t)
	const mission = "Mission from standard input.\n"
	var dryRun bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{dryRun: true, plan: true, coders: -1, mission: mission}, strings.NewReader(""), &dryRun, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
	var preview teamNewPreview
	if err := json.Unmarshal(dryRun.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	hooks.submit = func(_ context.Context, _ board.Store, _ board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
		var request board.TeamCreateRequest
		if err := json.Unmarshal([]byte(q.Payload), &request); err != nil || request.Mission != mission {
			t.Fatalf("submitted Mission = %q, err=%v", request.Mission, err)
		}
		return completeTeamNewResult(preview)
	}
	if err := runTeamNewWithHooks(teamNewOptions{yes: true, trust: preview.TrustToken, coders: -1, mission: "-"},
		strings.NewReader(mission), &bytes.Buffer{}, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
}

func TestTeamNewResumeUndoPrintsUndoProtectionReason(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	t.Chdir(fixture.project)
	q := reserveTeamNewAction(t, fixture, teamNewDefaultMission)
	record, found, err := fixture.store.ReadOwnerAction(q.ActionID)
	if err != nil || !found {
		t.Fatalf("saved action: found=%t err=%v", found, err)
	}
	var plan teamCreatePlan
	if err := json.Unmarshal(record.Payload, &plan); err != nil {
		t.Fatal(err)
	}
	if err := teamSaveProgress(fixture.store, q, teamSetupApplied, teamCompensating, board.AnswerResult{ActionID: q.ActionID}, plan); err != nil {
		t.Fatal(err)
	}
	hooks := quietTeamNewHooks(t)
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return true, nil }
	protects := 0
	hooks.protect = func() func() { protects++; return func() {} }
	hooks.submit = func(ctx context.Context, store board.Store, env board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
		return continueTeamCreate(ctx, store, env, board.OwnerActionRecord{State: teamCompensating}, q, preview.Plan,
			teamCreateOperations{afterUndo: preview.afterUndo})
	}
	var stdout bytes.Buffer
	_ = runTeamNewWithHooks(teamNewOptions{actionID: q.ActionID, coders: -1, mission: teamNewDefaultMission}, strings.NewReader("\n"), &stdout, fixture.resolve, hooks)
	if protects != 1 || !strings.Contains(stdout.String(), "while undo finishes") || strings.Contains(stdout.String(), "while Mission delivery finishes") {
		t.Fatalf("protects=%d output=%q", protects, stdout.String())
	}
}

func TestTeamNewYesWithoutDefaultsOrLeadRefuses(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	t.Chdir(fixture.project)
	path, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	err = runTeamNewWithHooks(teamNewOptions{yes: true, trust: "sha256:unused", coders: -1}, strings.NewReader(""), &bytes.Buffer{}, fixture.resolve, quietTeamNewHooks(t))
	if exitcode.GetExitCode(err) != 2 || !strings.Contains(err.Error(), "--lead") || !strings.Contains(err.Error(), "amq-board team defaults") || strings.Contains(err.Error(), "EOF") {
		t.Fatalf("no-defaults --yes error = %v", err)
	}
}

func TestTeamNewResumeAfterCommitRunsProtection(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	calls := 0
	operations := teamCreateOperations{afterLaunchCommit: func() { calls++ }, beforeMission: func() {
		if calls != 1 {
			t.Error("Mission path ran before protection")
		}
	}}
	result := continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: teamApplied}, fixture.answer, fixture.plan, operations)
	if calls != 1 || !result.Indeterminate {
		t.Fatalf("post-commit resume calls=%d result=%+v", calls, result)
	}
}

func TestTeamNewConfirmationPromptAndPreviewNameAuthority(t *testing.T) {
	input := newTeamNewInput(strings.NewReader(""))
	input.trustConfirmation, input.trustSession = true, "alpha"
	if prompt := teamNewConfirmationPrompt(input); !strings.Contains(prompt, "Enter to grant trust for alpha") {
		t.Fatalf("prompt = %q", prompt)
	}
	preview := teamNewPreview{trustConfirmation: true, Prepared: launchapi.PrepareResultV1{
		Preview: launchapi.PreviewV1{Authority: []string{"alpha-lead: disables Claude Code permission prompts"}},
		RequiredActions: []launchapi.RequiredActionV1{{Kind: launchapi.RequiredActionTrustConfirmation,
			Authority: []string{"alpha-lead: disables Claude Code permission prompts"}}},
	}}
	var output bytes.Buffer
	if err := printTeamNewPreview(&output, preview); err != nil || strings.Count(output.String(), "alpha-lead: disables Claude Code permission prompts") != 1 {
		t.Fatalf("authority preview = %q, %v", output.String(), err)
	}
}

func TestTeamNewCorruptBoardConfigReturnsReadError(t *testing.T) {
	for _, test := range []struct{ name, raw, want string }{
		{name: "file", raw: "{", want: "using defaults"},
		{name: "team section", raw: `{"team":7}`, want: "team configuration is invalid"},
		{name: "root entry", raw: `{"team":{"roots":[{"name":"alpha","project_root":"relative"}]}}`, want: "team configuration is invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTeamNewCommandFixture(t, "claude", "codex")
			t.Chdir(fixture.project)
			if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".amq", "board.json"), []byte(test.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			err := runTeamNewWithHooks(teamNewOptions{dryRun: true, coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &bytes.Buffer{}, fixture.resolve, quietTeamNewHooks(t))
			if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "not configured") {
				t.Fatalf("corrupt config error = %v", err)
			}
		})
	}
}

func TestTeamNewDocumentedClaudeDefaults(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "claude")
	t.Chdir(fixture.project)
	if err := runTeamDefaults([]string{"--lead", "claude:claude-opus-5-5", "--coders", "2:claude:claude-opus-5-5", "--launcher", "tmux"}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{dryRun: true, coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &output, fixture.resolve, quietTeamNewHooks(t)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "alpha-2") {
		t.Fatalf("documented defaults output = %q", output.String())
	}
}

// The owner runs amq team new from a hub folder, outside every repository,
// and selects the repository with --repo. Before Enter, the preview names the
// published coordinator that the lead brief relays to. A seat whose role is
// not exactly "coordinator" is no coordinator, and the preview says so.
func TestTeamNewPreviewFromHubFolderNamesThePublishedCoordinator(t *testing.T) {
	newTeamNewCommandFixture(t, "claude", "claude")
	for _, test := range []struct{ role, want string }{
		{"coordinator", "\nCoordinator: coordinator in session office; qualifying direct owner messages are relayed upward.\n"},
		{"coord", "\nNo coordinator is published; the lead brief has no upward relay command.\n"},
	} {
		t.Run(test.role, func(t *testing.T) {
			publishHubCoordinatorSeat(t, enterHubQueueForTest(t), "office", test.role)
			var output bytes.Buffer
			options := teamNewOptions{dryRun: true, repo: "alpha", coders: -1, mission: teamNewDefaultMission}
			if err := runTeamNewWithHooks(options, strings.NewReader(""), &output, resolveTeamNewPreviewContext(false), quietTeamNewHooks(t)); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), test.want) {
				t.Fatalf("preview = %q; want %q", output.String(), test.want)
			}
		})
	}
}

// Review finding: the preview showed a coordinator route, but Enter planned
// again from the live roster and checked the route only at launch, after the
// session and the repository setup were written. The advised resume then kept
// the saved route and launched the team without the relay rule. A changed role
// or a coordinator in another session now refuses before any write. A
// coordinator that quits keeps its identity record, so the route stays.
func TestTeamNewEnterRefusesOnlyAChangedCoordinatorRoute(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "claude")
	hubStore := enterHubQueueForTest(t)
	// The refusals write nothing, so the rows share one hub. sessionRoot is
	// set by the first submit.
	sessionRoot := ""
	leftState := func() string {
		for _, path := range []string{sessionRoot, filepath.Join(fixture.project, ".amqrc"), filepath.Join(fixture.project, ".amq", "launch.json")} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return path
			}
		}
		return ""
	}
	for _, test := range []struct{ name, session, role string }{
		{name: "role", session: "office", role: "coord"},
		{name: "session", session: "desk", role: "coordinator"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// On wrong code a refused row writes the session, and
			// the next rows would then fail for that state, not for their own case.
			if path := leftState(); path != "" {
				t.Fatalf("earlier row left state: %s", path)
			}
			publishHubCoordinatorSeat(t, hubStore, "office", "coordinator")
			hooks := quietTeamNewHooks(t)
			hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) {
				publishHubCoordinatorSeat(t, hubStore, test.session, test.role)
				return true, nil
			}
			applyCalls, actionID, actionStore := 0, "", board.Store{}
			hooks.submit = func(ctx context.Context, store board.Store, env board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
				sessionRoot, actionID, actionStore = preview.Plan.SessionRoot, q.ActionID, store
				return submitTeamNewActionWithApply(ctx, store, env, preview, q, fakeTeamNewCommittedApply(preview.Plan, &applyCalls))
			}
			var stdout bytes.Buffer
			options := teamNewOptions{repo: "alpha", coders: -1, mission: teamNewDefaultMission}
			err := runTeamNewWithHooks(options, strings.NewReader("\n"), &stdout, resolveTeamNewPreviewContext(false), hooks)
			if err == nil || !strings.Contains(err.Error(), "coordinator route changed") || applyCalls != 0 || actionID == "" {
				t.Fatalf("err = %v, apply calls = %d, output = %q", err, applyCalls, stdout.String())
			}
			if path := leftState(); path != "" {
				t.Fatalf("refused creation wrote %s", path)
			}
			// The check must run before the action is reserved.
			if _, found, err := actionStore.ReadOwnerAction(actionID); err != nil || found {
				t.Fatalf("refused creation reserved action %s: found %v, err %v", actionID, found, err)
			}
		})
	}
}

// The only Enter-path row that publishes a coordinator and expects creation
// to go on: the same coordinator, published again, keeps the route.
func TestTeamNewEnterGoesOnWithAnUnchangedCoordinatorRoute(t *testing.T) {
	newTeamNewCommandFixture(t, "claude", "claude")
	hubStore := enterHubQueueForTest(t)
	publishHubCoordinatorSeat(t, hubStore, "office", "coordinator")
	hooks := quietTeamNewHooks(t)
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) {
		publishHubCoordinatorSeat(t, hubStore, "office", "coordinator")
		return true, nil
	}
	applyCalls := 0
	hooks.submit = func(ctx context.Context, store board.Store, env board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
		return submitTeamNewActionWithApply(ctx, store, env, preview, q, fakeTeamNewCommittedApply(preview.Plan, &applyCalls))
	}
	var stdout bytes.Buffer
	options := teamNewOptions{repo: "alpha", coders: -1, mission: teamNewDefaultMission}
	if err := runTeamNewWithHooks(options, strings.NewReader("\n"), &stdout, resolveTeamNewPreviewContext(false), hooks); err != nil || applyCalls != 1 {
		t.Fatalf("err = %v, apply calls = %d, output = %q", err, applyCalls, stdout.String())
	}
}

// enterHubQueueForTest makes a hub folder with its own queue and board store,
// selects that queue for the fake amq, and enters the folder.
func enterHubQueueForTest(t *testing.T) board.Store {
	t.Helper()
	hub, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host, err := boardHostIDReadOnly(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	store := newTeamTestQueue(t, filepath.Join(hub, ".agent-mail"), host)
	t.Chdir(hub)
	return store
}

// publishHubCoordinatorSeat publishes the launched seat "coordinator" with
// role in one hub session, through the AMQ source reader and the board store,
// as amq-board sync does.
func publishHubCoordinatorSeat(t *testing.T, store board.Store, session, role string) {
	t.Helper()
	now := time.Now()
	identity := agentidentity.New("coordinator", "claude", "", now)
	identity.Launch = &agentidentity.LaunchFacts{Role: role}
	// An amq who agent row embeds the seat registration in the same way.
	seat := struct {
		Handle         string `json:"handle"`
		Active         bool   `json:"active"`
		PresenceSource string `json:"presence_source"`
		roster.RegistrationJSON
	}{"coordinator", true, "notifier_live", roster.Registration{Handle: "coordinator", Status: roster.Observed, Identity: &identity}.JSON()}
	env := boardContext{Root: store.BaseRoot, RootID: store.BaseRootID, BaseRoot: store.BaseRoot, BaseRootID: store.BaseRootID, Project: "hub", Me: "user"}
	name, path := mustTeamProofJSON(t, session), mustTeamProofJSON(t, filepath.Join(store.BaseRoot, session))
	result := source.BuildAMQ(source.AMQCapture{
		Env:         mustTeamProofJSON(t, env),
		SessionList: fmt.Appendf(nil, `{"sessions":[{"name":%s,"path":%s,"kind":"canonical","agents":["coordinator","user"]}]}`, name, path),
		Who:         fmt.Appendf(nil, `[{"name":%s,"agents":[%s]}]`, name, mustTeamProofJSON(t, seat)),
		Doctor:      map[string][]byte{session: []byte(`{"ops":{"agents":[{"handle":"coordinator","unread_count":0,"presence_status":"active","presence_source":"notifier_live"}]}}`)},
		ThreadOpen:  []byte(`{"schema":"amq/thread-open/v1","items":[]}`),
		ObservedAt:  now,
	})
	read := slices.ContainsFunc(result.Roster, func(entry board.RosterEntry) bool {
		return entry.Session == session && entry.Handle == "coordinator" && entry.Role == role
	})
	if result.Status != board.StatusOK || !read {
		t.Fatalf("hub seat did not read: %+v", result)
	}
	initial, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	results := []board.NamedResult{{Name: "amq", Result: result}, {Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: now}}}
	if _, err := store.CommitState(t.Context(), board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{Now: now, Results: results}}); err != nil {
		t.Fatal(err)
	}
}

func TestTeamNewScriptedTrustReusesTrustToken(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "pi", "agy")
	t.Chdir(fixture.project)
	hooks := quietTeamNewHooks(t)
	var dryRun bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{dryRun: true, plan: true, coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &dryRun, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
	var first teamNewPreview
	if err := json.Unmarshal(dryRun.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.TrustToken == "" || first.TrustToken == first.PlanDigest {
		t.Fatalf("invalid trust token = %q", first.TrustToken)
	}
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return false, errors.New("unexpected Enter") }
	submits := 0
	hooks.submit = func(_ context.Context, _ board.Store, _ board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
		submits++
		if preview.PlanDigest != first.PlanDigest || preview.TrustToken != first.TrustToken || preview.Expected.PlanDigest != first.PlanDigest {
			t.Fatalf("trust changed: first=%q/%q second=%q/%q", first.PlanDigest, first.TrustToken, preview.PlanDigest, preview.TrustToken)
		}
		return completeTeamNewResult(preview)
	}
	var stdout bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{yes: true, trust: first.TrustToken, coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &stdout, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
	if submits != 1 {
		t.Fatalf("submit calls = %d", submits)
	}
	stdout.Reset()
	err := runTeamNewWithHooks(teamNewOptions{yes: true, trust: first.PlanDigest, coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &stdout, fixture.resolve, hooks)
	if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), "PlanDigest is not the trust token") || submits != 1 {
		t.Fatalf("raw PlanDigest error = %v, submit calls = %d", err, submits)
	}
}

func TestTeamNewScriptedTrustRefusesChangedBinary(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "pi", "agy")
	t.Chdir(fixture.project)
	hooks := quietTeamNewHooks(t)
	var dryRun bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{dryRun: true, plan: true, coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &dryRun, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
	var preview teamNewPreview
	if err := json.Unmarshal(dryRun.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	executable := preview.Seats[0].Executable
	raw, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, append(raw, []byte("# changed after preview\n")...), 0o700); err != nil {
		t.Fatal(err)
	}
	submits := 0
	hooks.submit = func(context.Context, board.Store, board.Env, teamNewPreview, board.AnswerRequest) board.AnswerResult {
		submits++
		return board.AnswerResult{}
	}
	var stdout bytes.Buffer
	err = runTeamNewWithHooks(teamNewOptions{yes: true, trust: preview.TrustToken, coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &stdout, fixture.resolve, hooks)
	if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), "plan or trust facts changed") || submits != 0 {
		t.Fatalf("changed binary error = %v, submit calls = %d", err, submits)
	}
}

func reserveTeamNewAction(t *testing.T, fixture teamNewCommandFixture, mission string, edits ...func(*teamCreatePlan)) board.AnswerRequest {
	t.Helper()
	defaultsPath, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(defaultsPath)
	if err != nil || !found {
		t.Fatal(err)
	}
	request, err := teamNewRequest(teamNewOptions{coders: -1, mission: mission}, defaults, true, fixture.repository)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := makeTeamCreatePlan(request, fixture.repository, fixture.store, fixture.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	plan.Launcher = "tmux"
	for _, edit := range edits {
		edit(&plan)
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: fixture.answer.ActionID, Payload: string(payload)}
	if _, found, err := fixture.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve found=%t err=%v", found, err)
	}
	if err := teamSaveProgress(fixture.store, q, board.OwnerActionPending, teamSetupApplied, board.AnswerResult{ActionID: q.ActionID}, plan); err != nil {
		t.Fatal(err)
	}
	return q
}

func TestTeamNewResumeDefaultAndOriginalMission(t *testing.T) {
	for _, test := range []struct{ name, approved, resume string }{
		{name: "default mission", approved: teamNewDefaultMission, resume: teamNewDefaultMission},
		{name: "original custom mission", approved: "Inspect the saved plan.", resume: "Inspect the saved plan."},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTeamNewCommandFixture(t, "claude", "codex")
			t.Chdir(fixture.project)
			q := reserveTeamNewAction(t, fixture, test.approved)
			hooks := quietTeamNewHooks(t)
			hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return true, nil }
			submits := 0
			hooks.submit = func(_ context.Context, _ board.Store, _ board.Env, preview teamNewPreview, submitted board.AnswerRequest) board.AnswerResult {
				submits++
				var request board.TeamCreateRequest
				if err := json.Unmarshal([]byte(submitted.Payload), &request); err != nil || request.Mission != test.approved || submitted.ActionID != q.ActionID {
					t.Fatalf("resume request = %+v, err=%v", request, err)
				}
				return completeTeamNewResult(preview)
			}
			var stdout bytes.Buffer
			options := teamNewOptions{actionID: q.ActionID, coders: -1, mission: test.resume}
			if err := runTeamNewWithHooks(options, strings.NewReader("\n"), &stdout, fixture.resolve, hooks); err != nil {
				t.Fatal(err)
			}
			if submits != 1 {
				t.Fatalf("submit calls = %d", submits)
			}
		})
	}
}

func TestTeamNewResumeWrongMissionRefusesBeforeWrites(t *testing.T) {
	for _, resume := range []string{teamNewDefaultMission, "Different mission."} {
		t.Run(resume, func(t *testing.T) {
			fixture := newTeamNewCommandFixture(t, "claude", "codex")
			t.Chdir(fixture.project)
			q := reserveTeamNewAction(t, fixture, "Original custom mission.")
			hooks := quietTeamNewHooks(t)
			confirms, submits, refreshes := 0, 0, 0
			hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { confirms++; return true, nil }
			hooks.submit = func(context.Context, board.Store, board.Env, teamNewPreview, board.AnswerRequest) board.AnswerResult {
				submits++
				return board.AnswerResult{}
			}
			hooks.refresh = func(context.Context) int { refreshes++; return 0 }
			var stdout bytes.Buffer
			err := runTeamNewWithHooks(teamNewOptions{actionID: q.ActionID, coders: -1, mission: resume}, strings.NewReader("\n"), &stdout, fixture.resolve, hooks)
			if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), "same --mission text") || submits != 0 || refreshes != 0 || confirms != 0 {
				t.Fatalf("error=%v submits=%d refreshes=%d confirms=%d", err, submits, refreshes, confirms)
			}
		})
	}
}

func TestTeamNewFirstRunSavesDefaultsOnlyAfterConfirmation(t *testing.T) {
	for _, test := range []struct {
		name      string
		confirmed bool
	}{{"decline", false}, {"confirm", true}} {
		t.Run(test.name, func(t *testing.T) {
			confirmed := test.confirmed
			fixture := newTeamNewCommandFixture(t, "claude", "codex")
			t.Chdir(fixture.project)
			path, err := teamDefaultsPath()
			if err != nil {
				t.Fatal(err)
			}
			defaults, found, err := readTeamDefaults(path)
			if err != nil || !found {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			hooks := quietTeamNewHooks(t)
			// The board is read before the questions, and again after the
			// answers for the preview.
			questions, saves, submits, reads, readsBefore := 0, 0, 0, 0, 0
			resolve := func(ctx context.Context, cwd, amq string) (board.Store, board.Env, board.Snapshot, error) {
				reads++
				return fixture.resolve(ctx, cwd, amq)
			}
			hooks.questions = func(*teamNewInput, io.Writer, []board.TeamRepository, board.TeamRepository) (teamDefaults, error) {
				questions++
				readsBefore = reads
				return defaults, nil
			}
			hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return confirmed, nil }
			hooks.saveDefaults = func(path string, defaults teamDefaults) error {
				saves++
				return writeTeamDefaults(path, defaults)
			}
			hooks.submit = func(context.Context, board.Store, board.Env, teamNewPreview, board.AnswerRequest) board.AnswerResult {
				submits++
				return completeTeamNewResult(teamNewPreview{})
			}
			var stdout bytes.Buffer
			if err := runTeamNewWithHooks(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, strings.NewReader("\n"), &stdout, resolve, hooks); err != nil {
				t.Fatal(err)
			}
			if readsBefore != 1 || reads != 2 {
				t.Fatalf("board reads = %d before the questions, %d in all; want 1 and 2", readsBefore, reads)
			}
			_, statErr := os.Stat(path)
			want := 0
			if confirmed {
				want = 1
			}
			if questions != 1 || saves != want || submits != want || confirmed && statErr != nil || !confirmed && !os.IsNotExist(statErr) {
				t.Fatalf("questions=%d saves=%d submits=%d stat=%v", questions, saves, submits, statErr)
			}
		})
	}
}

func TestTeamNewDeclineAndInputRefusals(t *testing.T) {
	t.Run("decline", func(t *testing.T) {
		fixture := newTeamNewCommandFixture(t, "claude", "codex")
		t.Chdir(fixture.project)
		hooks := quietTeamNewHooks(t)
		hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return false, nil }
		hooks.submit = func(context.Context, board.Store, board.Env, teamNewPreview, board.AnswerRequest) board.AnswerResult {
			t.Fatal("decline submitted")
			return board.AnswerResult{}
		}
		var stdout bytes.Buffer
		if err := runTeamNewWithHooks(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, strings.NewReader("no\n"), &stdout, fixture.resolve, hooks); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stdout.String(), "Declined:") {
			t.Fatalf("output = %q", stdout.String())
		}
	})
	t.Run("piped Enter", func(t *testing.T) {
		_, err := confirmTeamNewTTY(newTeamNewInput(strings.NewReader("\n")), &bytes.Buffer{})
		if exitcode.GetExitCode(err) != 2 {
			t.Fatalf("piped Enter error = %v", err)
		}
	})
	t.Run("mission stdin needs scripted trust", func(t *testing.T) {
		err := runTeamNewWithHooks(teamNewOptions{mission: "-", coders: -1}, strings.NewReader("Mission"), &bytes.Buffer{}, nil, quietTeamNewHooks(t))
		if exitcode.GetExitCode(err) != 2 || !strings.Contains(err.Error(), "--yes --trust") {
			t.Fatalf("mission stdin error = %v", err)
		}
	})
	t.Run("saved action rejects changed flags", func(t *testing.T) {
		for _, name := range []string{"name", "repo"} {
			err := runTeamNewWithHooks(teamNewOptions{actionID: "A-01234567-0123456789ab", name: "changed", coders: -1,
				explicit: map[string]bool{name: true}}, strings.NewReader(""), &bytes.Buffer{}, nil, quietTeamNewHooks(t))
			if exitcode.GetExitCode(err) != 2 || !strings.Contains(err.Error(), "uses the saved request") {
				t.Fatalf("changed %s error = %v", name, err)
			}
		}
	})
	t.Run("missing launch choice", func(t *testing.T) {
		var stdout bytes.Buffer
		err := printTeamNewResult(&stdout, board.AnswerResult{ActionID: "A-01234567-0123456789ab", Choices: []board.TeamCreateChoice{{
			ActionID: "sha256:choice", Kind: "stale_conversation_decision", AllowedDecisions: []string{"fresh_once", "abort"}}}})
		if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), "needs a launch choice") || !strings.Contains(stdout.String(), "fresh_once") {
			t.Fatalf("missing choice error=%v output=%q", err, stdout.String())
		}
	})
}

func TestTeamChoicesMatchIgnoresAuthorityText(t *testing.T) {
	a := []board.TeamCreateChoice{{ActionID: "sha256:abc", Kind: "trust", ReasonCode: "untrusted", AllowedDecisions: []string{"trust", "deny"}}}
	b := []board.TeamCreateChoice{{ActionID: "sha256:abc", Kind: "trust", ReasonCode: "untrusted", AllowedDecisions: []string{"trust", "deny"}, Authority: []string{"different wording"}}}
	if !teamChoicesMatch(a, b) {
		t.Fatal("choices differing only in authority text should match")
	}
	c := []board.TeamCreateChoice{{ActionID: "sha256:def", Kind: "trust", ReasonCode: "untrusted", AllowedDecisions: []string{"trust", "deny"}}}
	if teamChoicesMatch(a, c) {
		t.Fatal("different action IDs should not match")
	}
}

func TestTeamNewResumeDoesNotResolveAmbiguousFolder(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	t.Chdir(fixture.project)
	q := reserveTeamNewAction(t, fixture, teamNewDefaultMission)
	configured := []board.TeamRepository{
		{Name: "team-one", ProjectRoot: fixture.project, Base: "main", Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"}},
		{Name: "team-two", ProjectRoot: fixture.project, Base: "dev", Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"}},
	}
	raw, err := json.Marshal(map[string]any{"team": map[string]any{"roots": configured}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".amq", "board.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	hooks := quietTeamNewHooks(t)
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return true, nil }
	hooks.submit = func(_ context.Context, _ board.Store, _ board.Env, preview teamNewPreview, _ board.AnswerRequest) board.AnswerResult {
		return completeTeamNewResult(preview)
	}
	if err := runTeamNewWithHooks(teamNewOptions{actionID: q.ActionID, coders: -1, mission: teamNewDefaultMission}, strings.NewReader("\n"), &bytes.Buffer{}, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
}

// A setup saved as a schema-1 plan, the way the board's web page saved it,
// cannot continue in the terminal flow. Resuming it says so in one plain
// sentence instead of a schema error.
func TestTeamNewActionIDRefusesAnOlderBoardSetup(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	if fixture.request.SchemaVersion != 1 || fixture.plan.Version != 1 {
		t.Fatalf("fixture plan is not schema 1: request=%d plan=%d", fixture.request.SchemaVersion, fixture.plan.Version)
	}
	q := fixture.answer
	if _, found, err := fixture.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve found=%t err=%v", found, err)
	}
	if err := teamSaveProgress(fixture.store, q, board.OwnerActionPending, board.OwnerActionPending, board.AnswerResult{ActionID: q.ActionID}, fixture.plan); err != nil {
		t.Fatal(err)
	}
	prepareCalls := 0
	prepare := func(context.Context, launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepareCalls++
		return launchapi.PrepareResultV1{}, launchapi.PrepareDetails{}, errors.New("prepare must not run")
	}
	_, err := previewSavedTeamCreate(t.Context(), fixture.store, fixture.env, q.ActionID, fixture.request.Mission, prepare)
	if err == nil || err.Error() != "This setup was started by an older board. Start it again with amq team new." || prepareCalls != 0 {
		t.Fatalf("schema-1 resume error = %v, prepare calls = %d", err, prepareCalls)
	}
}

// replaceTeamTestFolder moves a folder aside and copies it back, so the same
// path names a new folder with the same files and the same Git commit.
func replaceTeamTestFolder(t *testing.T, path string) {
	t.Helper()
	moved := path + ".replaced"
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(path, os.DirFS(moved)); err != nil {
		t.Fatal(err)
	}
}

// A token from an earlier preview named only the repository path, so a new
// folder at the same path with the same commit was accepted.
func TestTeamNewTrustTokenRefusesAReplacedRepositoryFolder(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "pi", "agy")
	t.Chdir(t.TempDir())
	hooks := quietTeamNewHooks(t)
	var dryRun bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{dryRun: true, plan: true, repo: "alpha", coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &dryRun, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
	var preview teamNewPreview
	if err := json.Unmarshal(dryRun.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	replaceTeamTestFolder(t, fixture.project)
	submits := 0
	hooks.submit = func(context.Context, board.Store, board.Env, teamNewPreview, board.AnswerRequest) board.AnswerResult {
		submits++
		return board.AnswerResult{}
	}
	err := runTeamNewWithHooks(teamNewOptions{yes: true, trust: preview.TrustToken, repo: "alpha", coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &bytes.Buffer{}, fixture.resolve, hooks)
	if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), "plan or trust facts changed") || submits != 0 {
		t.Fatalf("replaced folder error = %v, submit calls = %d", err, submits)
	}
}

// Submit built its plan again from the repository path alone, so a folder
// replaced after the preview was set up and launched.
func TestTeamNewSubmitRefusesARepositoryFolderReplacedAfterPreview(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	t.Chdir(t.TempDir())
	if err := fixture.store.Commit(t.Context(), board.Acquisition{ProjectID: fixture.state.ProjectID, Input: fixture.state.Input}); err != nil {
		t.Fatal(err)
	}
	hooks := quietTeamNewHooks(t)
	var dryRun bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{dryRun: true, plan: true, repo: "alpha", coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &dryRun, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
	var preview teamNewPreview
	if err := json.Unmarshal(dryRun.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	hooks.refresh = func(context.Context) int {
		replaceTeamTestFolder(t, fixture.project)
		return 0
	}
	applyCalls := 0
	var submitted board.AnswerRequest
	hooks.submit = func(ctx context.Context, store board.Store, env board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
		submitted = q
		return submitTeamNewActionWithApply(ctx, store, env, preview, q, fakeTeamNewCommittedApply(preview.Plan, &applyCalls))
	}
	err := runTeamNewWithHooks(teamNewOptions{yes: true, trust: preview.TrustToken, repo: "alpha", coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &bytes.Buffer{}, fixture.resolve, hooks)
	if err == nil || !strings.Contains(err.Error(), "repository folder changed") || applyCalls != 0 {
		t.Fatalf("replaced folder error = %v, apply calls = %d", err, applyCalls)
	}
	if _, found, err := fixture.store.ReadOwnerAction(submitted.ActionID); err != nil || found {
		t.Fatalf("replaced folder reserved the action: found=%t err=%v", found, err)
	}
}

// resumeTeamNewAction resumes q with amq team new --action-id and a fake
// submit, and returns the submit calls.
func resumeTeamNewAction(t *testing.T, fixture teamNewCommandFixture, q board.AnswerRequest) (int, error) {
	t.Helper()
	hooks := quietTeamNewHooks(t)
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return true, nil }
	submits := 0
	hooks.submit = func(_ context.Context, _ board.Store, _ board.Env, preview teamNewPreview, _ board.AnswerRequest) board.AnswerResult {
		submits++
		return completeTeamNewResult(preview)
	}
	err := runTeamNewWithHooks(teamNewOptions{actionID: q.ActionID, coders: -1, mission: teamNewDefaultMission}, strings.NewReader("\n"), &bytes.Buffer{}, fixture.resolve, hooks)
	return submits, err
}

// Resume read the saved plan without looking at the folder, so a saved
// action continued in a new folder at the same path. The refusal names the
// way back: the original folder at its path resumes again.
func TestTeamNewResumeRefusesARepositoryFolderReplacedAfterSave(t *testing.T) {
	for _, row := range []struct {
		name            string
		change, restore func(t *testing.T, project string)
	}{
		{name: "replaced", change: replaceTeamTestFolder, restore: func(t *testing.T, project string) {
			if err := os.RemoveAll(project); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(project+".replaced", project); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "missing", change: func(t *testing.T, project string) {
			if err := os.Rename(project, project+".moved"); err != nil {
				t.Fatal(err)
			}
		}, restore: func(t *testing.T, project string) {
			if err := os.Rename(project+".moved", project); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := newTeamNewCommandFixture(t, "claude", "codex")
			t.Chdir(t.TempDir())
			q := reserveTeamNewAction(t, fixture, teamNewDefaultMission)
			row.change(t, fixture.project)
			submits, err := resumeTeamNewAction(t, fixture, q)
			if err == nil || !strings.Contains(err.Error(), fixture.project+" is missing or is another folder now; put the original folder back there") || submits != 0 {
				t.Fatalf("%s folder resume error = %v, submit calls = %d", row.name, err, submits)
			}
			row.restore(t, fixture.project)
			if submits, err := resumeTeamNewAction(t, fixture, q); err != nil || submits != 1 {
				t.Fatalf("resume with the original folder back: error = %v, submit calls = %d", err, submits)
			}
		})
	}
}

// The same folder resumes: after a restart that gave its disk another device
// number, from a plan saved before the folder identity, and after new work in
// the folder.
func TestTeamNewResumeAcceptsTheSameRepositoryFolder(t *testing.T) {
	for _, row := range []struct {
		name   string
		edit   func(t *testing.T, plan *teamCreatePlan)
		change func(t *testing.T, project string)
	}{
		{name: "renumbered device", edit: func(t *testing.T, plan *teamCreatePlan) {
			parts := strings.Split(plan.RepositoryID, ":")
			if len(parts) != 4 {
				t.Fatalf("folder identity = %q", plan.RepositoryID)
			}
			device, err := strconv.ParseUint(parts[2], 16, 64)
			if err != nil {
				t.Fatalf("folder identity = %q: %v", plan.RepositoryID, err)
			}
			parts[2] = strconv.FormatUint(device+1, 16)
			plan.RepositoryID = strings.Join(parts, ":")
		}},
		{name: "no saved identity", edit: func(_ *testing.T, plan *teamCreatePlan) { plan.RepositoryID = "" }},
		{name: "new file and commit", change: func(t *testing.T, project string) {
			if err := os.WriteFile(filepath.Join(project, "notes.txt"), []byte("work\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"-C", project, "-c", "user.email=a@b", "-c", "user.name=a", "-c", "maintenance.auto=false", "commit", "-q", "--allow-empty", "-m", "work"}
			if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git commit: %v: %s", err, output)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := newTeamNewCommandFixture(t, "claude", "codex")
			t.Chdir(t.TempDir())
			var edits []func(*teamCreatePlan)
			if row.edit != nil {
				edits = append(edits, func(plan *teamCreatePlan) { row.edit(t, plan) })
			}
			q := reserveTeamNewAction(t, fixture, teamNewDefaultMission, edits...)
			if row.change != nil {
				row.change(t, fixture.project)
			}
			if submits, err := resumeTeamNewAction(t, fixture, q); err != nil || submits != 1 {
				t.Fatalf("%s resume error = %v, submit calls = %d", row.name, err, submits)
			}
		})
	}
}

// savedTeamNewAction previews a team with the real launch Prepare, saves its
// action, and returns operations that check the previewed trust facts and
// count the launch applies.
func savedTeamNewAction(t *testing.T) (teamNewCommandFixture, teamNewPreview, board.AnswerRequest, teamCreateOperations, *int) {
	t.Helper()
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	defaultsPath, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(defaultsPath)
	if err != nil || !found {
		t.Fatal(err)
	}
	request, err := teamNewRequest(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, defaults, true, fixture.repository)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := loadConfig(fixture.project)
	preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, fixture.repository, fixture.answer.ActionID, launchapi.PrepareDetailed)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(preview.Request)
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(payload)}
	if _, found, err := fixture.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve found=%t err=%v", found, err)
	}
	applyCalls := new(int)
	operations := newTeamTestOperations(t, fixture.base, false, applyCalls)
	operations.expectedTrust = &preview.Expected
	operations.confirmedTrust = true
	operations.prepareDetailed = launchapi.PrepareDetailed
	operations.apply = fakeTeamNewCommittedApply(preview.Plan, applyCalls)
	return fixture, preview, q, operations, applyCalls
}

// A folder that took the repository path after submit got the setup files
// and was launched.
func TestTeamNewSetupRefusesARepositoryFolderReplacedAfterTheActionIsSaved(t *testing.T) {
	fixture, preview, q, operations, applyCalls := savedTeamNewAction(t)
	operations.afterSessionCreate = func() { replaceTeamTestFolder(t, fixture.project) }
	result := continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, q, preview.Plan, operations)
	if !strings.Contains(result.Reason, "repository folder changed") || !strings.Contains(result.Reason, "put the original folder back") || !strings.Contains(result.Reason, q.ActionID) || *applyCalls != 0 {
		t.Fatalf("replaced folder setup result = %+v, apply calls = %d", result, *applyCalls)
	}
	// The check before setup keeps the action at session-created, so a resume
	// with the original folder back sets up that folder and launches.
	record, found, err := fixture.store.ReadOwnerAction(q.ActionID)
	if err != nil || !found || record.State != teamSessionCreated {
		t.Fatalf("saved action state = %q (found=%t, err=%v), want %q: setup ran in the replaced folder", record.State, found, err, teamSessionCreated)
	}
	if err := os.RemoveAll(fixture.project); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(fixture.project+".replaced", fixture.project); err != nil {
		t.Fatal(err)
	}
	operations.afterSessionCreate = nil
	if resumed := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, q, operations, func(context.Context) bool { return true }); *applyCalls != 1 {
		t.Fatalf("resume with the original folder = %+v, apply calls = %d", resumed, *applyCalls)
	}
}

// Setup wrote its files into a folder that took the repository path while
// setup ran, and a resume with the original folder back skipped setup.
func TestTeamNewSetupStopsWhenTheRepositoryFolderIsReplacedWhileItRuns(t *testing.T) {
	fixture, preview, q, operations, applyCalls := savedTeamNewAction(t)
	operations.beforeSetupApply = func() { replaceTeamTestFolder(t, fixture.project) }
	result := continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, q, preview.Plan, operations)
	name := preview.Plan.Request.Name
	want := "the repository folder changed while setup ran; inspect both folders; " + teamStartAgain(teamSetupApplying, fixture.base, name)
	if !result.Indeterminate || !strings.HasPrefix(result.Reason, want) || !strings.Contains(result.Reason, board.Quote([]string{"amq", "session", "remove", "--root", fixture.base, name})) || *applyCalls != 0 {
		t.Fatalf("folder replaced during setup = %+v, apply calls = %d", result, *applyCalls)
	}
	record, found, err := fixture.store.ReadOwnerAction(q.ActionID)
	if err != nil || !found || record.State != teamSetupApplying {
		t.Fatalf("saved action state = %q (found=%t, err=%v), want %q", record.State, found, err, teamSetupApplying)
	}
}

// The launch compared the trust facts without the repository folder, so a
// folder replaced after setup was launched.
func TestTeamNewLaunchRefusesARepositoryFolderReplacedAfterTheActionIsSaved(t *testing.T) {
	fixture, preview, q, operations, applyCalls := savedTeamNewAction(t)
	operations.prepareDetailed = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		replaceTeamTestFolder(t, fixture.project)
		return launchapi.PrepareDetailed(ctx, request)
	}
	result := continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, q, preview.Plan, operations)
	want := "the repository folder changed after the preview; put the original folder back at its path, then resume with amq team new --action-id " + q.ActionID
	if !strings.HasPrefix(result.Reason, want) || *applyCalls != 0 {
		t.Fatalf("replaced folder launch result = %+v, apply calls = %d", result, *applyCalls)
	}
}

// The launch compares the repository path too: a symlink to the same folder
// has the same folder ID and plan digest, so only the path shows the change.
func TestTeamNewTrustRefusesASymlinkPathToTheSameFolder(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	defaultsPath, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(defaultsPath)
	if err != nil || !found {
		t.Fatal(err)
	}
	request, err := teamNewRequest(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, defaults, true, fixture.repository)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := loadConfig(fixture.project)
	preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, fixture.repository, fixture.answer.ActionID, launchapi.PrepareDetailed)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(fixture.project, alias); err != nil {
		t.Fatal(err)
	}
	plan := preview.Plan
	plan.Repository.ProjectRoot = alias
	prepareRequest, err := teamPrepareRequest(plan, fixture.store, fixture.env)
	if err != nil {
		t.Fatal(err)
	}
	prepared, detailed, err := launchapi.PrepareDetailed(t.Context(), prepareRequest)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _, err := teamNewTrustFacts(plan, plan.Request, prepared, detailed)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.RepositoryID != preview.Expected.RepositoryID || fresh.PlanDigest != preview.Expected.PlanDigest || fresh.TrustProjectRoot == preview.Expected.TrustProjectRoot {
		t.Fatalf("the symlink must differ from the preview only in its path: preview %+v, symlink %+v", preview.Expected, fresh)
	}
	if err := checkTeamNewTrust(preview.Expected, plan, prepared, detailed); !errors.Is(err, errTeamRepositoryFolderChanged) {
		t.Fatalf("symlink path trust error = %v", err)
	}
}

// One run lists every missing setup step that team new can find, in the order
// of its checks and each with its fix, instead of stopping at the first one.
// An error that is not a setup step stops the run after the steps. It never
// asks the defaults questions when it must refuse, and --plan prints
// nothing.
func TestTeamNewListsEveryMissingSetupStep(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	t.Chdir(fixture.project)
	defaultsPath, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	boardConfig := filepath.Join(os.Getenv("HOME"), ".amq", "board.json")
	for _, test := range []struct {
		name                 string
		noConfig, noDefaults bool
		options              teamNewOptions
		board                string // "missing" or "unsafe"
		exit                 int
		want                 []string // in this order from the start; a single entry is the whole text
	}{
		{"worktree not configured, coder model and board missing", true, true,
			teamNewOptions{plan: true, lead: "claude:claude-opus-5-5", coders: 1}, "missing", exitcode.ExitUsage,
			[]string{"team new needs 3 setup steps", "1. Git worktree", "is not configured for team new; add it with amq-board team roots add",
				"2. coder harness and full model are required; pass --harness and --coder-model", "3. board directory missing", "amq-board sync --init"}},
		{"coder model and board missing", false, true,
			teamNewOptions{plan: true, lead: "claude:claude-opus-5-5", coders: 1}, "missing", exitcode.ExitUsage,
			[]string{"team new needs 2 setup steps", "1. coder harness and full model are required", "2. board directory missing"}},
		// The questions would be asked, then the run would refuse for the
		// missing board and drop the answers.
		{"interactive, no defaults, coder model and board missing", false, true,
			teamNewOptions{coders: 1}, "missing", exitcode.ExitUsage,
			[]string{"team new needs 3 setup steps", "1. no team defaults are saved; fix the other steps and team new asks for them, or pass --lead",
				"2. coder harness and full model are required", "3. board directory missing"}},
		{"interactive, worktree not configured and no defaults", true, true,
			teamNewOptions{coders: -1}, "", exitcode.ExitUsage,
			[]string{"team new needs 2 setup steps", "1. Git worktree", "is not configured for team new",
				"2. no team defaults are saved; fix the other steps and team new asks for them, or pass --lead"}},
		// PR 3020 review found that a later request error hid the steps: a
		// coder flag without --coders, or an invalid --consultant, printed
		// only itself. With no defaults the questions supply the coders, so
		// that coder flag is not an error yet.
		{"interactive, no defaults, a coder flag without --coders, board missing", false, true,
			teamNewOptions{coders: -1, harness: "codex", coderModel: "gpt-5.5"}, "missing", exitcode.ExitUsage,
			[]string{"team new needs 2 setup steps", "1. no team defaults are saved; fix the other steps", "2. board directory missing"}},
		{"no defaults and board missing, then an invalid consultant stops the run", false, true,
			teamNewOptions{coders: -1, consultants: teamNewChoiceList{"bad"}, explicit: map[string]bool{"consultant": true}}, "missing", exitcode.ExitUsage,
			[]string{"team new needs 2 setup steps", "1. no team defaults are saved", "2. board directory missing",
				"\nThen the run stopped: invalid --consultant: expected harness:full-model-id"}},
		// PR 3020 review found that --yes with no defaults stopped the run
		// and dropped the missing board it had found.
		{"--yes, no defaults and board missing", false, true,
			teamNewOptions{yes: true, trust: "sha256:" + strings.Repeat("0", 64), coders: -1}, "missing", exitcode.ExitUsage,
			[]string{"team new needs 2 setup steps", "1. --yes without saved defaults requires --lead", "2. board directory missing"}},
		// PR 3020 review found a false coder step: the stand-in for the
		// worktree had no harness. It has the harness that the printed roots
		// add command sets, so a coder model alone completes the coder.
		{"worktree not configured, a lead and a coder model", true, true,
			teamNewOptions{plan: true, lead: "claude:claude-opus-5-5", coders: 1, coderModel: "claude-opus-5-5"}, "", exitcode.ExitUsage,
			[]string{"Git worktree", "is not configured for team new; add it with amq-board team roots add"}},
		// An error that is not a setup step is not numbered as one, and its
		// exit code is kept.
		{"worktree not configured, then an unsafe board stops the run", true, false,
			teamNewOptions{plan: true, coders: -1}, "unsafe", exitcode.ExitError,
			[]string{"team new needs 1 setup step; fix it, then run it again:", "1. Git worktree", "is not configured for team new",
				"\nThen the run stopped: board directory missing or unsafe; recovery required"}},
		{"one missing step prints as before", false, false,
			teamNewOptions{plan: true, coders: -1}, "missing", exitcode.ExitError,
			[]string{board.ErrBoardDirectoryMissing.Error()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Each case moves the parts it lacks aside and puts them back.
			for path, remove := range map[string]bool{defaultsPath: test.noDefaults, boardConfig: test.noConfig, fixture.store.Dir: test.board != ""} {
				if remove {
					if err := os.Rename(path, path+".off"); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := errors.Join(os.RemoveAll(path), os.Rename(path+".off", path)); err != nil {
							t.Error(err)
						}
					})
				}
			}
			if test.board == "unsafe" {
				if err := os.Symlink(t.TempDir(), fixture.store.Dir); err != nil {
					t.Fatal(err)
				}
			}
			// A stub resolver with the real store read.
			resolve := func(ctx context.Context, _, _ string) (board.Store, board.Env, board.Snapshot, error) {
				state, err := fixture.store.ReadContext(ctx)
				return fixture.store, fixture.env, state, err
			}
			var stdout bytes.Buffer
			test.options.mission = teamNewDefaultMission
			err := runTeamNewWithHooks(test.options, strings.NewReader(""), &stdout, resolve, quietTeamNewHooks(t))
			if err == nil || exitcode.GetExitCode(err) != test.exit || stdout.Len() != 0 {
				t.Fatalf("team new = %v (exit %d), stdout %q", err, exitcode.GetExitCode(err), stdout.String())
			}
			if len(test.want) == 1 && err.Error() != test.want[0] {
				t.Fatalf("team new error = %q, want %q", err, test.want[0])
			}
			if !strings.HasPrefix(err.Error(), test.want[0]) {
				t.Fatalf("team new error does not start with %q:\n%v", test.want[0], err)
			}
			if stopped := "Then the run stopped"; strings.Contains(err.Error(), stopped) != strings.Contains(strings.Join(test.want, ""), stopped) {
				t.Fatalf("team new error and the wanted parts differ on %q:\n%v", stopped, err)
			}
			rest := err.Error()
			for _, want := range test.want {
				_, after, found := strings.Cut(rest, want)
				if !found {
					t.Fatalf("team new error lacks %q after the earlier parts:\n%v", want, err)
				}
				rest = after
			}
		})
	}
}
