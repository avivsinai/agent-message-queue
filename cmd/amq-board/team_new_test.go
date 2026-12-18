package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestTeamNewRepositorySelectsCanonicalGitTopLevel(t *testing.T) {
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("git", "init", project).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	subdir := filepath.Join(project, "one", "two")
	if err := os.MkdirAll(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	repository := board.TeamRepository{Name: "demo", ProjectRoot: project}
	selected, err := teamNewRepository(subdir, "", []board.TeamRepository{repository})
	if err != nil || selected.ProjectRoot != project {
		t.Fatalf("selected = %+v, err=%v", selected, err)
	}
	byName, err := teamNewRepository(t.TempDir(), "demo", []board.TeamRepository{repository})
	if err != nil || byName.Name != "demo" {
		t.Fatalf("named selection = %+v, err=%v", byName, err)
	}
	if _, err := teamNewRepository(subdir, "missing", []board.TeamRepository{repository}); err == nil {
		t.Fatal("unknown repository was accepted")
	}
}

func TestTeamNewRequestUsesDefaultsAndCoderOverrides(t *testing.T) {
	defaults := teamDefaults{Launcher: "ghostty", Seats: []board.TeamCreateSeat{
		{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"},
		{Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"},
		{Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"},
	}}
	repository := board.TeamRepository{Name: "demo", Harness: "claude"}
	request, err := teamNewRequest(teamNewOptions{coders: -1}, defaults, true, repository)
	if err != nil {
		t.Fatal(err)
	}
	if request.Name != "demo" || request.Launcher != "ghostty" || request.Mission != teamNewDefaultMission || len(request.Seats) != 3 {
		t.Fatalf("request = %+v", request)
	}
	request, err = teamNewRequest(teamNewOptions{name: "mixed", coders: 1, harness: "codex", coderModel: "gpt-5.5", launcher: "tmux"}, defaults, true, repository)
	if err != nil {
		t.Fatal(err)
	}
	if request.Name != "mixed" || len(request.Seats) != 2 || request.Seats[1].Harness != "codex" || request.Seats[1].Model != "gpt-5.5" || request.Launcher != "tmux" {
		t.Fatalf("override request = %+v", request)
	}
	request, err = teamNewRequest(teamNewOptions{coders: 0}, defaults, true, repository)
	if err != nil || len(request.Seats) != 1 {
		t.Fatalf("lead-only request = %+v, err=%v", request, err)
	}
}

func fakeTeamNewPrepare(project string) func(context.Context, launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
	return func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		participants := make([]launchapi.ParticipantPreviewV1, 0, len(request.Intent.Participants))
		for _, participant := range request.Intent.Participants {
			argv := append([]string{filepath.Join("/fake", participant.Executable)}, participant.Args...)
			preview := launchapi.ParticipantPreviewV1{Handle: participant.Handle, Runnable: true,
				Command: &launchapi.CommandV1{Argv: argv, Cwd: project, EnvOverlay: map[string]string{"TOKEN": "do-not-print"}}}
			if participant.Worktree != nil {
				preview.Worktree = &launchapi.WorktreePreviewV1{Path: participant.Worktree.Path}
			}
			participants = append(participants, preview)
		}
		return launchapi.PrepareResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			Outcome: launchapi.PrepareOutcomeReady, SubjectDigest: "sha256:" + strings.Repeat("4", 64), PlanDigest: "sha256:" + strings.Repeat("a", 64),
			Preview: launchapi.PreviewV1{Target: request.Target, Backend: request.Launcher, Participants: participants}}, nil
	}
}

func TestTeamNewPreviewUsesExistingPlanAndWritesNoAction(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	repository := board.TeamRepository{Name: "demo", ProjectRoot: fixture.project, Base: "HEAD", Harness: "claude",
		Models:             map[string]string{"lead": "claude-opus-5-5", "standard": "model-coder"},
		HarnessModels:      map[string]map[string]string{"codex": {"gpt": "gpt-5.5"}, "pi": {"gpt": "openai/gpt-5.5:high"}, "agy": {"pro": "gemini-3-pro"}},
		LauncherPreference: []string{"tmux", "commands"}}
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
		Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"},
			{Type: "coder", Harness: "codex", Model: "gpt-5.5"}, {Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"},
			{Type: "coder", Harness: "agy", Model: "gemini-3-pro"}}}
	prepare := fakeTeamNewPrepare(fixture.project)
	cfg, warnings := loadConfig(fixture.project)
	if len(warnings) != 0 {
		t.Fatalf("config warnings = %v", warnings)
	}
	preview, err := previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, repository, fixture.answer.ActionID, prepare)
	if err != nil {
		t.Fatal(err)
	}
	if preview.PlanDigest != "sha256:"+strings.Repeat("a", 64) || len(preview.Seats) != 4 {
		t.Fatalf("preview = %+v", preview)
	}
	for i, harness := range []string{"claude", "codex", "pi", "agy"} {
		if preview.Seats[i].Harness != harness || !strings.HasPrefix(preview.Seats[i].Executable, "/fake/") {
			t.Fatalf("seat %d = %+v", i, preview.Seats[i])
		}
		if !slices.Contains(preview.Seats[i].EnvOverlayKeys, "TOKEN") {
			t.Fatalf("seat %d environment keys = %v", i, preview.Seats[i].EnvOverlayKeys)
		}
	}
	encoded, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	var human bytes.Buffer
	if err := printTeamNewPreview(&human, preview); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("do-not-print")) || strings.Contains(human.String(), "do-not-print") {
		t.Fatal("preview exposed an environment value")
	}
	if bytes.Contains(encoded, []byte(fixture.base)) || bytes.Contains(encoded, []byte("fleet_data")) {
		t.Fatal("preview exposed the private saved plan")
	}
	if _, found, err := fixture.store.LookupOwnerAction(fixture.answer); err != nil || found {
		t.Fatalf("preview reserved an action: found=%t err=%v", found, err)
	}
}

func TestTeamNewDryRunCommandUsesDefaultsAndWritesNothing(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	if output, err := exec.Command("git", "init", "-q", fixture.project).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	repository := board.TeamRepository{Name: "alpha", ProjectRoot: fixture.project, Base: "HEAD", Harness: "claude",
		Models:             map[string]string{"lead": "claude-opus-5-5", "standard": "model-coder"},
		HarnessModels:      map[string]map[string]string{"codex": {"gpt": "gpt-5.5"}, "pi": {"gpt": "openai/gpt-5.5:high"}, "agy": {"pro": "gemini-3-pro"}},
		LauncherPreference: []string{"tmux", "commands"}}
	rawConfig, err := json.Marshal(map[string]any{"team": map[string]any{"roots": []board.TeamRepository{repository}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".amq", "board.json"), rawConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	defaults := teamDefaults{Launcher: "tmux", Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"},
		{Type: "coder", Harness: "codex", Model: "gpt-5.5"}, {Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"},
		{Type: "coder", Harness: "agy", Model: "gemini-3-pro"}}}
	defaultsPath, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeTeamDefaults(defaultsPath, defaults); err != nil {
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
	syncCalls := 0
	sync := func([]string) int { syncCalls++; return 0 }
	resolve := func(context.Context, string, string) (board.Store, board.Env, board.Snapshot, error) {
		return fixture.store, fixture.env, fixture.state, nil
	}
	var stdout bytes.Buffer
	if err := runTeamNewPreview(teamNewOptions{dryRun: true, coders: -1, repo: fixture.project}, strings.NewReader(""), &stdout, sync, fakeTeamNewPrepare(fixture.project), resolve); err != nil {
		t.Fatal(err)
	}
	if syncCalls != 1 || !strings.Contains(stdout.String(), "Dry run:") || !strings.Contains(stdout.String(), "Plan digest: sha256:") {
		t.Fatalf("dry-run output = %q, sync calls = %d", stdout.String(), syncCalls)
	}
	for _, harness := range []string{"claude", "codex", "pi", "agy"} {
		if !strings.Contains(stdout.String(), harness) {
			t.Fatalf("dry-run omitted %s: %q", harness, stdout.String())
		}
	}
	actions, err := filepath.Glob(filepath.Join(fixture.store.Dir, "owner-actions", "*.json"))
	if err != nil || len(actions) != 0 {
		t.Fatalf("dry-run actions = %v, err=%v", actions, err)
	}
	if _, err := os.Stat(filepath.Join(fixture.project, ".amqrc")); !os.IsNotExist(err) {
		t.Fatalf("dry-run changed project .amqrc: %v", err)
	}
}

func TestTeamNewRefusesAgyRootWithoutBoardPrepare(t *testing.T) {
	if slices.Contains(launchapi.Compatibility().Features, "agy_adapter_v1") {
		t.Skip("board agy Prepare is available")
	}
	defaults := teamDefaults{Launcher: "tmux", Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "codex", Model: "gpt-5.5"}}}
	repository := board.TeamRepository{Name: "demo", Harness: "agy"}
	if _, err := teamNewRequest(teamNewOptions{coders: -1}, defaults, true, repository); err == nil {
		t.Fatal("agy root was offered without board agy Prepare")
	}
}

func TestTeamNewAbsentHarnessCatalogMeansNoCatalog(t *testing.T) {
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "mixed", Repository: "demo", Mission: "Read.", Launcher: "tmux",
		Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "codex", Model: "gpt-5.5"}}}
	repository := board.TeamRepository{Name: "demo", Harness: "claude", Models: map[string]string{"lead": "claude-opus-5-5"}, LauncherPreference: []string{"tmux", "commands"}}
	if _, _, err := teamFleet(request, teamActionRepository(request, repository)); err == nil {
		t.Fatal("codex seat resolved without a codex catalog")
	}
}
