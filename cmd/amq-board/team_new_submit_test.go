package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/launch"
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
	for _, args := range [][]string{{"init", "-q", fixture.project}, {"-C", fixture.project, "-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "init"}} {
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
	script := "#!/bin/sh\nexec " + shellTestQuote(self) + " -test.run=^TestTeamCreateFakeCommand$ -- \"$@\"\n"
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
	hooks.questions = func(*teamNewInput, io.Writer, board.TeamRepository) (teamDefaults, error) {
		return teamDefaults{}, errors.New("unexpected defaults questions")
	}
	hooks.refresh = func() int { return 0 }
	hooks.protect = func() func() { return func() {} }
	hooks.now = func() time.Time { return time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) }
	hooks.saveDefaults = func(string, teamDefaults) error { return errors.New("unexpected defaults write") }
	return hooks
}

func completeTeamNewResult(preview teamNewPreview) board.AnswerResult {
	return board.AnswerResult{ActionID: preview.ActionID, Session: preview.Request.Name,
		Recipient: preview.Request.Name + "-lead", Thread: "thread-" + preview.Request.Name, Outcome: "done"}
}

func TestTeamNewEngineAppliesThePreviewedTrust(t *testing.T) {
	fixture, repository, request := teamNewPreviewFixture(t)
	cfg, _ := loadConfig(fixture.project)
	preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, repository, fixture.answer.ActionID, fakeTeamNewPrepare(fixture.project))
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
	operations.prepareDetailed = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launch.PrepareResult, error) {
		prepared, detailed, err := fakeTeamNewPrepare(fixture.project)(ctx, request)
		if prepared.PlanDigest != preview.PlanDigest {
			t.Fatalf("fresh Prepare digest = %q, preview = %q", prepared.PlanDigest, preview.PlanDigest)
		}
		prepared.RequiredActions = []launchapi.RequiredActionV1{{ActionID: "sha256:" + strings.Repeat("1", 64),
			Kind: launchapi.RequiredActionTrustConfirmation, AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject}}}
		return prepared, detailed, err
	}
	result := continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, q, preview.Plan, operations)
	if result.Reason != "" || result.Indeterminate || result.ID == "" || applyCalls != 1 {
		t.Fatalf("creation result = %+v, apply calls = %d", result, applyCalls)
	}
}

func TestTeamNewZeroFlagsOneEnterSubmitsExactPreview(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	t.Chdir(fixture.project)
	hooks := quietTeamNewHooks(t)
	confirms, refreshes, protects, submits := 0, 0, 0, 0
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { confirms++; return true, nil }
	hooks.refresh = func() int { refreshes++; return 0 }
	hooks.protect = func() func() { protects++; return func() {} }
	hooks.submit = func(_ context.Context, _ board.Store, _ board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
		submits++
		if preview.PlanDigest == "" || preview.Expected.PlanDigest != preview.PlanDigest || q.ActionID != preview.ActionID {
			t.Fatalf("submitted preview = %+v, request = %+v", preview, q)
		}
		var request board.TeamCreateRequest
		if err := json.Unmarshal([]byte(q.Payload), &request); err != nil || request.Mission != teamNewDefaultMission {
			t.Fatalf("submitted request = %+v, err=%v", request, err)
		}
		return completeTeamNewResult(preview)
	}
	var stdout bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, strings.NewReader("\n"), &stdout, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
	if confirms != 1 || refreshes != 1 || protects != 1 || submits != 1 || !strings.Contains(stdout.String(), "Team alpha launched") || !strings.Contains(stdout.String(), "Ctrl-C and SIGHUP are ignored until 2030-01-02T03:14:05Z") {
		t.Fatalf("calls=%d/%d/%d/%d output=%q", confirms, refreshes, protects, submits, stdout.String())
	}
}

func TestTeamNewScriptedTrustReusesPlanDigest(t *testing.T) {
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
	hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return false, errors.New("unexpected Enter") }
	submits := 0
	hooks.submit = func(_ context.Context, _ board.Store, _ board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
		submits++
		if preview.PlanDigest != first.PlanDigest || preview.Expected.PlanDigest != first.PlanDigest {
			t.Fatalf("digest changed: first=%q second=%q", first.PlanDigest, preview.PlanDigest)
		}
		return completeTeamNewResult(preview)
	}
	var stdout bytes.Buffer
	if err := runTeamNewWithHooks(teamNewOptions{yes: true, trust: first.PlanDigest, coders: -1, mission: teamNewDefaultMission}, strings.NewReader(""), &stdout, fixture.resolve, hooks); err != nil {
		t.Fatal(err)
	}
	if submits != 1 {
		t.Fatalf("submit calls = %d", submits)
	}
}

func reserveTeamNewAction(t *testing.T, fixture teamNewCommandFixture, mission string) board.AnswerRequest {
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
			hooks.confirm = func(*teamNewInput, io.Writer) (bool, error) { return true, nil }
			submits, refreshes := 0, 0
			hooks.submit = func(context.Context, board.Store, board.Env, teamNewPreview, board.AnswerRequest) board.AnswerResult {
				submits++
				return board.AnswerResult{}
			}
			hooks.refresh = func() int { refreshes++; return 0 }
			var stdout bytes.Buffer
			err := runTeamNewWithHooks(teamNewOptions{actionID: q.ActionID, coders: -1, mission: resume}, strings.NewReader("\n"), &stdout, fixture.resolve, hooks)
			if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), "same --mission text") || submits != 0 || refreshes != 0 {
				t.Fatalf("error=%v submits=%d refreshes=%d", err, submits, refreshes)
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
			questions, saves, submits := 0, 0, 0
			hooks.questions = func(*teamNewInput, io.Writer, board.TeamRepository) (teamDefaults, error) {
				questions++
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
			if err := runTeamNewWithHooks(teamNewOptions{coders: -1, mission: teamNewDefaultMission}, strings.NewReader("\n"), &stdout, fixture.resolve, hooks); err != nil {
				t.Fatal(err)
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
}
