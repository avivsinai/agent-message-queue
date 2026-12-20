package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func newTeamNewBrowserFixture(t *testing.T) (teamNewCommandFixture, board.TeamRepository, board.TeamCreateRequest) {
	t.Helper()
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	published, err := fixture.store.CommitState(t.Context(), board.Acquisition{ProjectID: fixture.state.ProjectID, Input: fixture.state.Input})
	if err != nil {
		t.Fatal(err)
	}
	fixture.state = published
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: fixture.repository.Name,
		Mission: "Read the plan.", Launcher: "tmux", Seats: []board.TeamCreateSeat{
			{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"},
			{Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"},
		}}
	return fixture, fixture.repository, request
}

type teamNewBrowserRunner struct {
	t        *testing.T
	base     string
	baseID   string
	project  string
	root     string
	validate func(context.Context) error
	sent     bool
}

func (r *teamNewBrowserRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func (r *teamNewBrowserRunner) boardEnvironment() []string { return nil }

func (r *teamNewBrowserRunner) boardInitialActor() string { return "user" }

func (r *teamNewBrowserRunner) pinBoardContext(initial boardContext, _ []string, validate func(context.Context) error) board.Runner {
	r.root = initial.Root
	r.validate = validate
	return r
}

func (r *teamNewBrowserRunner) validateBoard(ctx context.Context) error {
	if r.validate == nil {
		return nil
	}
	return r.validate(ctx)
}

func (r *teamNewBrowserRunner) boardAMQExecutable() string { return "/usr/bin/amq" }

func (r *teamNewBrowserRunner) boardVersionMatches(context.Context) bool { return true }

func (r *teamNewBrowserRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	r.t.Helper()
	if len(argv) < 2 || argv[0] != "amq" {
		r.t.Fatalf("unexpected in-process command: %v", argv)
	}
	args := argv[1:]
	if slices.Equal(args, []string{"--version"}) {
		return []byte("test-version\n"), nil
	}
	child := filepath.Join(r.base, "alpha")
	write := func(value any) ([]byte, error) {
		raw, err := json.Marshal(value)
		if err != nil {
			r.t.Fatal(err)
		}
		return raw, nil
	}
	switch args[0] {
	case "env":
		root := teamTestFlag(args, "--root")
		if root == "" {
			root = r.root
			if root == "" {
				root = r.base
			}
		}
		result := boardContext{Root: root, BaseRoot: r.base, BaseRootID: r.baseID, RootID: r.baseID, Me: "user"}
		if root == child {
			result.RootID, result.Session = "child-tree-id", "alpha"
		} else if root != r.base {
			r.t.Fatalf("unexpected env root %q", root)
		}
		return write(result)
	case "session":
		if len(args) >= 2 && args[1] == "list" {
			return write(map[string]any{"sessions": []any{}})
		}
		if len(args) < 4 || args[1] != "create" || args[2] != "alpha" || teamTestFlag(args, "--root") != r.base {
			r.t.Fatalf("unexpected session command: %v", args)
		}
		if err := fsq.EnsureRootDirs(child); err != nil {
			r.t.Fatal(err)
		}
		return write(map[string]any{"name": "alpha", "path": child, "agents": []string{}})
	case "setup":
		if teamTestFlag(args, "--project-root") != r.project || teamTestFlag(args, "--root") != child || !filepath.IsAbs(teamTestFlag(args, "--fleet")) {
			r.t.Fatalf("unexpected setup command: %v", args)
		}
		fleetData, err := os.ReadFile(teamTestFlag(args, "--fleet"))
		if err != nil {
			r.t.Fatal(err)
		}
		fleet, err := internallaunch.ParseProjectConfig(filepath.Join(r.project, ".amq", "launch.json"), fleetData)
		if err != nil {
			r.t.Fatal(err)
		}
		preview := teamSetupPreviewResult{Digest: "sha256:" + strings.Repeat("a", 64), ProjectRoot: r.project, QueueRoot: child,
			DefaultSession: "alpha", Agents: fleet.Agents, Layout: fleet.Layout, Named: fleet.Named, RecoverExitedSeats: fleet.RecoverExitedSeats,
			LauncherPreference: []string{"tmux", "commands"}, AvailableLaunchers: []string{"tmux"}}
		if slices.Contains(args, "--preview") {
			return write(teamSetupResult{Status: "preview", Preview: preview, Written: []string{}})
		}
		if teamTestFlag(args, "--apply") != preview.Digest {
			r.t.Fatalf("unexpected setup apply: %v", args)
		}
		agents := make([]string, 0, len(fleet.Agents))
		for _, agent := range fleet.Agents {
			agents = append(agents, agent.Handle)
		}
		if err := config.WriteConfig(filepath.Join(child, "meta", "config.json"), config.Config{Version: 1, CreatedUTC: "2026-01-01T00:00:00Z", Agents: agents}, false); err != nil {
			r.t.Fatal(err)
		}
		return write(teamSetupResult{Status: "configured", Preview: preview, Written: []string{".amq/launch.json"}})
	default:
		r.t.Fatalf("unexpected in-process command: %v", argv)
		return nil, nil
	}
}

func (r *teamNewBrowserRunner) execute(_ context.Context, _ board.Env, _ string, _ []string, stdin io.Reader) ([]byte, error) {
	r.t.Helper()
	mission, err := io.ReadAll(stdin)
	if err != nil || len(mission) == 0 || r.sent {
		r.t.Fatalf("invalid in-process Mission delivery: bytes=%d sent=%t err=%v", len(mission), r.sent, err)
	}
	r.sent = true
	return []byte(`{"id":"message-one","thread":"p2p/alpha-lead__user","to":["alpha-lead"],"outbox":{"written":true}}`), nil
}

// Review finding: PR #2779 reported that the HTTP fixture started Git and fake-AMQ child processes. This runner handles every AMQ call in process.
func newTeamNewBrowserHTTPFixture(t *testing.T) (teamNewCommandFixture, board.TeamCreateRequest) {
	t.Helper()
	base := newTeamCreateTestEnvWithProbe(t, "", false)
	base.env.Run = &teamNewBrowserRunner{t: t, base: base.base, baseID: base.store.BaseRootID, project: base.project}
	writeTeamNewHostID(t)
	repository := board.TeamRepository{Name: "alpha", ProjectRoot: base.project, Base: "HEAD", Harness: "claude",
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
	published, err := base.store.CommitState(t.Context(), board.Acquisition{ProjectID: base.state.ProjectID, Input: base.state.Input})
	if err != nil {
		t.Fatal(err)
	}
	base.state = published
	previousVersion := version
	version = "test-version"
	t.Cleanup(func() { version = previousVersion })
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: repository.Name,
		Mission: "Read the plan.", Launcher: "tmux", Seats: []board.TeamCreateSeat{
			{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"},
			{Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"},
		}}
	return teamNewCommandFixture{teamCreateTestEnv: base, repository: repository}, request
}

func prepareTeamNewBrowserHTTP(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
	participants := make([]launchapi.ParticipantPreviewV1, len(request.Intent.Participants))
	details := launchapi.PrepareDetails{Participants: make([]launchapi.PrepareParticipantDetails, len(request.Intent.Participants))}
	desired := make([]string, len(request.Intent.Participants))
	for i, participant := range request.Intent.Participants {
		executable := participant.Executable
		if !filepath.IsAbs(executable) {
			executable = filepath.Join("/usr/bin", executable)
		}
		cwd := request.Target.ProjectRoot
		var worktree *launchapi.WorktreePreviewV1
		if participant.Cwd != nil {
			cwd = participant.Cwd.Path
		}
		if participant.Worktree != nil {
			cwd = participant.Worktree.Path
			worktree = &launchapi.WorktreePreviewV1{Path: participant.Worktree.Path, Action: launchapi.WorktreeCreateV1, BaseRef: participant.Worktree.Base}
		}
		participants[i] = launchapi.ParticipantPreviewV1{Handle: participant.Handle, Runnable: true,
			Command:  &launchapi.CommandV1{Argv: append([]string{executable}, participant.Args...), Cwd: cwd},
			Worktree: worktree, PlannedOutcome: launchapi.PrepareOutcomeReady}
		details.Participants[i] = launchapi.PrepareParticipantDetails{Handle: participant.Handle,
			Executable: &launchapi.PrepareExecutableIdentity{Consulted: executable, Identity: json.RawMessage(`{"identity":"fixture"}`)}}
		desired[i] = participant.Handle
	}
	return launchapi.PrepareResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
		Outcome: launchapi.PrepareOutcomeActionRequired, SubjectDigest: "sha256:" + strings.Repeat("2", 64), PlanDigest: "sha256:" + strings.Repeat("1", 64),
		RequiredActions: []launchapi.RequiredActionV1{{ActionID: "sha256:" + strings.Repeat("3", 64), Kind: launchapi.RequiredActionTrustConfirmation,
			AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject}}},
		Preview: launchapi.PreviewV1{Target: request.Target, Backend: request.Launcher, Participants: participants,
			Roster: launchapi.RosterDriftV1{Desired: desired}}}, details, nil
}

func prepareTeamNewBrowserWithoutTrustQuestion(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
	prepared, details, err := launchapi.PrepareDetailed(ctx, request)
	prepared.RequiredActions = nil
	return prepared, details, err
}

func fakeTeamNewBrowserCommittedApply(preview teamNewBrowserPreview, calls *int) func(context.Context, launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
	return func(_ context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		*calls++
		handles := make([]string, 0, len(preview.Seats))
		for _, seat := range preview.Seats {
			handles = append(handles, seat.Handle)
		}
		return launchapi.ApplyResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			Outcome: "applied", Disposition: launchapi.MutationDispositionCommittedV1, SubjectDigest: request.SubjectDigest,
			Backend: preview.Launcher, BindingGeneration: "generation", Roster: launchapi.RosterDriftV1{Desired: handles, Present: handles}}, nil
	}
}

func previewTeamNewBrowser(t *testing.T, authority *teamNewBrowserAuthority, fixture teamNewCommandFixture, request board.TeamCreateRequest) (teamNewBrowserPreview, board.AnswerResult) {
	t.Helper()
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	result := authority.preview(t.Context(), fixture.store, fixture.env, fixture.state, board.AnswerRequest{Action: board.ActionTeamCreatePreview, Payload: string(raw)})
	if result.Reason != "" {
		return teamNewBrowserPreview{}, result
	}
	var preview teamNewBrowserPreview
	if err := json.Unmarshal(result.Payload, &preview); err != nil {
		t.Fatalf("preview payload: %v; result = %+v", err, result)
	}
	return preview, result
}

func startTeamNewBrowser(t *testing.T, authority *teamNewBrowserAuthority, fixture teamNewCommandFixture, preview teamNewBrowserPreview) board.AnswerResult {
	t.Helper()
	return startTeamNewBrowserRequest(t, authority, fixture, preview, preview.Request)
}

func teamNewBrowserStartQuery(t *testing.T, preview teamNewBrowserPreview, request string) board.AnswerRequest {
	t.Helper()
	payload, err := json.Marshal(board.TeamCreateBrowserStart{Version: 1, ActionID: preview.ActionID, PreviewedAt: preview.PreviewedAt,
		ConfirmationDigest: preview.ConfirmationDigest, Request: request})
	if err != nil {
		t.Fatal(err)
	}
	return board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(payload)}
}

func startTeamNewBrowserRequest(t *testing.T, authority *teamNewBrowserAuthority, fixture teamNewCommandFixture, preview teamNewBrowserPreview, request string) board.AnswerResult {
	t.Helper()
	return authority.start(t.Context(), fixture.store, fixture.env, fixture.state, teamNewBrowserStartQuery(t, preview, request))
}

func requireNoTeamNewBrowserReservation(t *testing.T, fixture teamNewCommandFixture, preview teamNewBrowserPreview) {
	t.Helper()
	query := fixture.answer
	query.ActionID = preview.ActionID
	query.Payload = preview.Request
	if _, found, err := fixture.store.LookupOwnerAction(query); err != nil || found {
		t.Fatalf("browser preview reserved an action: found=%t err=%v", found, err)
	}
}

func teamNewBrowserFileSet(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		value := info.Mode().String()
		if info.Mode().IsRegular() {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(raw)
			value += ":" + hex.EncodeToString(sum[:])
		}
		files[rel] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestTeamNewBrowserPreviewCreatesOnlyLockAndBindsExactCommand(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	lockPath := filepath.Join(fixture.store.Dir, "owner-answer.lock")
	if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	before := teamNewBrowserFileSet(t, fixture.store.Dir)
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	result := ownerAnswer(t.Context(), fixture.store, fixture.env)(t.Context(), board.AnswerRequest{Action: board.ActionTeamCreatePreview, Payload: string(raw)})
	if result.Reason != "" {
		t.Fatalf("production Preview result = %+v", result)
	}
	var preview teamNewBrowserPreview
	if err := json.Unmarshal(result.Payload, &preview); err != nil {
		t.Fatal(err)
	}
	if result.ActionID == "" || preview.ActionID != result.ActionID || preview.ConfirmationDigest == "" || preview.TrustToken == "" {
		t.Fatalf("preview result = %+v, preview = %+v", result, preview)
	}
	if len(preview.Seats) != 2 || preview.Seats[0].Executable == "" || len(preview.Seats[0].Argv) < 2 || preview.Seats[0].Argv[0] != preview.Seats[0].Executable {
		t.Fatalf("preview command facts = %+v", preview.Seats)
	}
	after := teamNewBrowserFileSet(t, fixture.store.Dir)
	changes := []string{}
	for path, value := range after {
		if before[path] != value {
			changes = append(changes, path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			changes = append(changes, "removed "+path)
		}
	}
	if len(changes) != 1 || changes[0] != "owner-answer.lock" {
		t.Fatalf("Preview board file changes = %v, before = %v, after = %v", changes, before, after)
	}
	requireNoTeamNewBrowserReservation(t, fixture, preview)
}

func TestTeamNewBrowserStartAppliesPreviewAndReplays(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	applyCalls := 0
	authority := &teamNewBrowserAuthority{prepareDetailed: prepareTeamNewBrowserWithoutTrustQuestion}
	preview, _ := previewTeamNewBrowser(t, authority, fixture, request)
	authority.apply = fakeTeamNewBrowserCommittedApply(preview, &applyCalls)
	refused := preview
	refused.ConfirmationDigest = strings.Repeat("0", 64)
	if result := startTeamNewBrowser(t, authority, fixture, refused); result.Reason == "" {
		t.Fatalf("invalid confirmation succeeded: %+v", result)
	}
	requireNoTeamNewBrowserReservation(t, fixture, preview)
	result := startTeamNewBrowser(t, authority, fixture, preview)
	if result.Reason != "" || result.ID == "" || applyCalls != 1 {
		t.Fatalf("Start result = %+v, Apply calls = %d", result, applyCalls)
	}
	replay := startTeamNewBrowser(t, authority, fixture, preview)
	if replay.Reason != "" || replay.ID != result.ID || applyCalls != 1 {
		t.Fatalf("Start replay = %+v, Apply calls = %d", replay, applyCalls)
	}
	now := fixture.env.Now().Add(16 * time.Minute)
	fixture.env.Now = func() time.Time { return now }
	restarted := &teamNewBrowserAuthority{prepareDetailed: func(context.Context, launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		return launchapi.PrepareResultV1{}, launchapi.PrepareDetails{}, errors.New("Prepare must not run for a saved result")
	}}
	late := startTeamNewBrowser(t, restarted, fixture, preview)
	if late.Reason != "" || late.ID != result.ID || applyCalls != 1 {
		t.Fatalf("expired restart replay = %+v, Apply calls = %d", late, applyCalls)
	}
}

func TestTeamNewBrowserSavedIndeterminateReturnsWithoutPrepareAfterRestart(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	authority := &teamNewBrowserAuthority{prepareDetailed: prepareTeamNewBrowserWithoutTrustQuestion}
	preview, _ := previewTeamNewBrowser(t, authority, fixture, request)
	applyCalls := 0
	apply := fakeTeamNewBrowserCommittedApply(preview, &applyCalls)
	authority.apply = func(ctx context.Context, input launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		result, err := apply(ctx, input)
		configPath := filepath.Join(fixture.base, "meta", "config.json")
		raw, readErr := os.ReadFile(configPath)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if writeErr := os.WriteFile(configPath, append(raw, '\n'), 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
		return result, err
	}
	first := startTeamNewBrowser(t, authority, fixture, preview)
	if !first.Indeterminate || first.ActionID != preview.ActionID || applyCalls != 1 {
		t.Fatalf("post-Apply Start = %+v, Apply calls = %d", first, applyCalls)
	}
	now := fixture.env.Now().Add(16 * time.Minute)
	fixture.env.Now = func() time.Time { return now }
	restarted := &teamNewBrowserAuthority{prepareDetailed: func(context.Context, launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		return launchapi.PrepareResultV1{}, launchapi.PrepareDetails{}, errors.New("Prepare must not run for an uncertain saved action")
	}}
	replayed := startTeamNewBrowser(t, restarted, fixture, preview)
	if !replayed.Indeterminate || replayed.ActionID != preview.ActionID || !strings.Contains(replayed.Reason, "inspect") || !replayed.Replayed || applyCalls != 1 {
		t.Fatalf("uncertain restart replay = %+v, first = %+v, Apply calls = %d", replayed, first, applyCalls)
	}
}

func TestTeamNewBrowserRefusesDrift(t *testing.T) {
	for _, test := range []struct {
		name           string
		reason         string
		previewRefusal bool
		mutateRequest  func(*board.TeamCreateRequest, *teamNewBrowserPreview)
		mutatePrepare  func(*launchapi.PrepareResultV1, *launchapi.PrepareDetails)
		mutateFiles    func(*testing.T, teamNewCommandFixture, teamNewBrowserPreview)
	}{
		{name: "mission", reason: "confirmation", mutateRequest: func(request *board.TeamCreateRequest, _ *teamNewBrowserPreview) {
			request.Mission = "Different mission."
		}},
		{name: "model", reason: "confirmation", mutateRequest: func(request *board.TeamCreateRequest, _ *teamNewBrowserPreview) { request.Seats[0].Model = "changed" }},
		{name: "digest", reason: "confirmation", mutateRequest: func(_ *board.TeamCreateRequest, preview *teamNewBrowserPreview) {
			preview.ConfirmationDigest = strings.Repeat("0", 64)
		}},
		{name: "configured root", reason: "confirmation", mutateFiles: func(t *testing.T, _ teamNewCommandFixture, _ teamNewBrowserPreview) {
			configPath := filepath.Join(os.Getenv("HOME"), ".amq", "board.json")
			raw, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			var config map[string]any
			if err := json.Unmarshal(raw, &config); err != nil {
				t.Fatal(err)
			}
			root := config["team"].(map[string]any)["roots"].([]any)[0].(map[string]any)
			root["project_root"] = t.TempDir()
			raw, err = json.Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(configPath, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "executable", reason: "confirmation", mutateFiles: func(t *testing.T, _ teamNewCommandFixture, preview teamNewBrowserPreview) {
			executable := preview.Seats[0].Executable
			raw, err := os.ReadFile(executable)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(executable, append(raw, []byte("# drift\n")...), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.WriteFile(executable, raw, 0o700) })
		}},
		{name: "prepared handle", reason: "participant", previewRefusal: true, mutatePrepare: func(prepared *launchapi.PrepareResultV1, _ *launchapi.PrepareDetails) {
			prepared.Preview.Participants[0].Handle = "unexpected"
		}},
		{name: "details handle", reason: "participant", previewRefusal: true, mutatePrepare: func(_ *launchapi.PrepareResultV1, details *launchapi.PrepareDetails) {
			details.Participants[0].Handle = "unexpected"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, _, request := newTeamNewBrowserFixture(t)
			authority := &teamNewBrowserAuthority{prepareDetailed: func(ctx context.Context, input launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
				prepared, details, err := prepareTeamNewBrowserWithoutTrustQuestion(ctx, input)
				if test.mutatePrepare != nil {
					test.mutatePrepare(&prepared, &details)
				}
				return prepared, details, err
			}}
			preview, previewResult := previewTeamNewBrowser(t, authority, fixture, request)
			if test.previewRefusal {
				if !strings.Contains(previewResult.Reason, test.reason) {
					t.Fatalf("Preview refusal = %q, want substring %q", previewResult.Reason, test.reason)
				}
				return
			}
			if previewResult.Reason != "" {
				t.Fatalf("Preview failed before drift: %+v", previewResult)
			}
			applyCalls := 0
			authority.apply = fakeTeamNewBrowserCommittedApply(preview, &applyCalls)
			if test.mutateRequest != nil {
				test.mutateRequest(&request, &preview)
			}
			if test.mutateFiles != nil {
				test.mutateFiles(t, fixture, preview)
			}
			raw, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			result := startTeamNewBrowserRequest(t, authority, fixture, preview, string(raw))
			if !strings.Contains(result.Reason, test.reason) || applyCalls != 0 {
				t.Fatalf("changed Start = %+v, want reason substring %q, Apply calls = %d", result, test.reason, applyCalls)
			}
			requireNoTeamNewBrowserReservation(t, fixture, preview)
		})
	}
}

func TestTeamNewBrowserConfirmationExpiryAndFutureSkew(t *testing.T) {
	for _, test := range []struct {
		name string
		age  time.Duration
	}{
		{name: "expired", age: 16 * time.Minute},
		{name: "future", age: -2 * time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, _, request := newTeamNewBrowserFixture(t)
			authority := &teamNewBrowserAuthority{prepareDetailed: prepareTeamNewBrowserWithoutTrustQuestion}
			preview, _ := previewTeamNewBrowser(t, authority, fixture, request)
			applyCalls := 0
			authority.apply = fakeTeamNewBrowserCommittedApply(preview, &applyCalls)
			now := fixture.env.Now().Add(test.age)
			fixture.env.Now = func() time.Time { return now }
			result := startTeamNewBrowser(t, authority, fixture, preview)
			if result.Reason == "" {
				t.Fatalf("%s confirmation accepted: %+v", test.name, result)
			}
			requireNoTeamNewBrowserReservation(t, fixture, preview)
		})
	}
}

func TestTeamNewBrowserPasskeyTriggersFailClosedBeforeReserve(t *testing.T) {
	for _, test := range []struct {
		name   string
		trust  bool
		signed bool
		mutate func(*launchapi.PrepareParticipantDetails)
	}{
		{name: "trust question", trust: true, mutate: func(*launchapi.PrepareParticipantDetails) {}},
		{name: "bypass flag", signed: true, mutate: func(participant *launchapi.PrepareParticipantDetails) {
			participant.BypassArgs = []string{"--dangerously-skip-permissions"}
		}},
		{name: "approvals reviewer", signed: true, mutate: func(participant *launchapi.PrepareParticipantDetails) {
			participant.ApprovalReviewer = "codex-reviewer"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, request := newTeamNewBrowserHTTPFixture(t)
			authority := &teamNewBrowserAuthority{prepareDetailed: func(ctx context.Context, input launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
				prepared, details, err := prepareTeamNewBrowserHTTP(ctx, input)
				if !test.trust {
					prepared.RequiredActions = nil
					prepared.Outcome = launchapi.PrepareOutcomeReady
				}
				test.mutate(&details.Participants[0])
				return prepared, details, err
			}}
			authority.execute = fixture.env.Run.(*teamNewBrowserRunner).execute
			preview, result := previewTeamNewBrowser(t, authority, fixture, request)
			if result.Reason != "" || !preview.PasskeyRequired {
				t.Fatalf("passkey preview = %+v, result = %+v", preview, result)
			}
			applyCalls := 0
			authority.apply = fakeTeamNewBrowserCommittedApply(preview, &applyCalls)
			start := startTeamNewBrowser(t, authority, fixture, preview)
			if !start.PasskeyRequired || start.Reason == "" || applyCalls != 0 {
				t.Fatalf("passkey Start = %+v, Apply calls = %d", start, applyCalls)
			}
			requireNoTeamNewBrowserReservation(t, fixture, preview)
			if test.signed {
				query := teamNewBrowserStartQuery(t, preview, preview.Request)
				query.SetSignoffProof(board.TeamCreateSignoffDigest("credential-one", preview.ActionID, preview.ConfirmationDigest), "credential-one")
				query.SetSignoffDeadline(fixture.env.Now().Add(time.Minute))
				query.SetSignoffGuard(func(context.Context) error { return nil })
				started := authority.start(t.Context(), fixture.store, fixture.env, fixture.state, query)
				if started.Reason != "" || started.ID == "" || applyCalls != 1 {
					t.Fatalf("signed independent-trigger Start = %+v, Apply calls = %d", started, applyCalls)
				}
			}
		})
	}
}

func TestTeamNewBrowserSignedStartAppliesAndReplays(t *testing.T) {
	fixture, request := newTeamNewBrowserHTTPFixture(t)
	authority := &teamNewBrowserAuthority{prepareDetailed: prepareTeamNewBrowserHTTP}
	authority.execute = fixture.env.Run.(*teamNewBrowserRunner).execute
	preview, result := previewTeamNewBrowser(t, authority, fixture, request)
	if result.Reason != "" || !preview.PasskeyRequired {
		t.Fatalf("signed Start preview = %+v, result = %+v", preview, result)
	}
	applyCalls := 0
	authority.apply = fakeTeamNewBrowserCommittedApply(preview, &applyCalls)

	seed := sha256.Sum256([]byte("team browser HTTP signoff"))
	private := ed25519.NewKeyFromSeed(seed[:])
	der, err := x509.MarshalPKIXPublicKey(private.Public())
	if err != nil {
		t.Fatal(err)
	}
	key := passkey.Key{CredentialID: "team-browser-credential", SPKI: base64.RawURLEncoding.EncodeToString(der), Alg: -8, RPID: "localhost", Origin: "http://localhost:1234"}
	live := &board.Live{WriteToken: "write-token", Now: func() time.Time { return fixture.env.Now() }}
	live.SetSignoffKey(&key, func(context.Context) *passkey.Key { return &key })
	live.TeamCreateDigest = func(ctx context.Context, query board.AnswerRequest, credential string) (string, error) {
		return authority.signoffDigest(ctx, fixture.store, fixture.env, query, credential)
	}
	live.Submit = ownerAnswerWithTeamAuthority(t.Context(), fixture.store, fixture.env, authority)
	handler := live.Handler("write-token", "localhost:1234")
	post := func(path string, fields map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://localhost:1234/write-token/"+path, bytes.NewReader(raw))
		req.Host = "localhost:1234"
		req.Header.Set("Origin", "http://localhost:1234")
		req.Header.Set("X-AMQ-Write-Token", "write-token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	query := teamNewBrowserStartQuery(t, preview, preview.Request)
	fields := map[string]string{"action": query.Action, "action_id": query.ActionID, "payload": query.Payload}
	response := post("signoff/challenge", fields)
	if response.Code != http.StatusOK {
		t.Fatalf("challenge HTTP %d: %s", response.Code, response.Body.String())
	}
	var issued map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	challenge, err := base64.RawURLEncoding.DecodeString(issued["challenge"])
	if err != nil {
		t.Fatal(err)
	}
	clientData, authenticator, signature := passkeyTestAssertion(private, challenge, "http://localhost:1234")
	fields["nonce"], fields["credential_id"] = issued["nonce"], key.CredentialID
	fields["client_data_json"] = base64.RawURLEncoding.EncodeToString(clientData)
	fields["authenticator_data"] = base64.RawURLEncoding.EncodeToString(authenticator)
	fields["signature"] = base64.RawURLEncoding.EncodeToString(signature)
	if response := post("signoff/verify", fields); response.Code != http.StatusOK {
		t.Fatalf("verify HTTP %d: %s", response.Code, response.Body.String())
	}
	now := fixture.env.Now().Add(16 * time.Second)
	fixture.env.Now = func() time.Time { return now }
	fields = map[string]string{"action": query.Action, "action_id": query.ActionID, "payload": query.Payload, "nonce": issued["nonce"]}
	response = post("signoff/answer", fields)
	if response.Code != http.StatusOK {
		t.Fatalf("answer HTTP %d: %s", response.Code, response.Body.String())
	}
	var started board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if started.Reason != "" || started.ID == "" || applyCalls != 1 {
		t.Fatalf("signed HTTP Start = %+v, Apply calls = %d", started, applyCalls)
	}
	replayed := startTeamNewBrowser(t, authority, fixture, preview)
	if replayed.Reason != "" || replayed.ID != started.ID || applyCalls != 1 {
		t.Fatalf("unsigned saved replay = %+v, Apply calls = %d", replayed, applyCalls)
	}
}

func TestTeamNewBrowserInvalidAssertionsRefuseBeforeReserve(t *testing.T) {
	for _, test := range []struct {
		name  string
		proof func(board.AnswerRequest, teamNewBrowserPreview, string) board.AnswerRequest
	}{
		{name: "wrong digest", proof: func(query board.AnswerRequest, _ teamNewBrowserPreview, credential string) board.AnswerRequest {
			query.SetSignoffProof(strings.Repeat("0", 64), credential)
			return query
		}},
		{name: "other action", proof: func(query board.AnswerRequest, preview teamNewBrowserPreview, credential string) board.AnswerRequest {
			otherActionID := preview.ActionID[:len(preview.ActionID)-1] + "0"
			if otherActionID == preview.ActionID {
				otherActionID = preview.ActionID[:len(preview.ActionID)-1] + "1"
			}
			query.SetSignoffProof(board.TeamCreateSignoffDigest(credential, otherActionID, preview.ConfirmationDigest), credential)
			return query
		}},
		{name: "expired", proof: func(query board.AnswerRequest, preview teamNewBrowserPreview, credential string) board.AnswerRequest {
			query.SetSignoffProof(board.TeamCreateSignoffDigest(credential, preview.ActionID, preview.ConfirmationDigest), credential)
			query.SetSignoffDeadline(time.Unix(1, 0))
			return query
		}},
		{name: "key changed", proof: func(query board.AnswerRequest, preview teamNewBrowserPreview, credential string) board.AnswerRequest {
			query.SetSignoffProof(board.TeamCreateSignoffDigest(credential, preview.ActionID, preview.ConfirmationDigest), credential)
			query.SetSignoffGuard(func(context.Context) error { return errors.New("registered passkey changed") })
			return query
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, _, request := newTeamNewBrowserFixture(t)
			authority := &teamNewBrowserAuthority{}
			preview, _ := previewTeamNewBrowser(t, authority, fixture, request)
			applyCalls := 0
			authority.apply = fakeTeamNewBrowserCommittedApply(preview, &applyCalls)
			query := teamNewBrowserStartQuery(t, preview, preview.Request)
			query.SetSignoffDeadline(fixture.env.Now().Add(time.Minute))
			query.SetSignoffGuard(func(context.Context) error { return nil })
			query = test.proof(query, preview, "credential-one")
			result := authority.start(t.Context(), fixture.store, fixture.env, fixture.state, query)
			if result.Reason == "" || !result.PasskeyRequired || applyCalls != 0 {
				t.Fatalf("invalid assertion Start = %+v, Apply calls = %d", result, applyCalls)
			}
			requireNoTeamNewBrowserReservation(t, fixture, preview)
		})
	}
}

func TestTeamNewBrowserSignoffDigestVerifiesConfirmation(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	authority := &teamNewBrowserAuthority{}
	preview, _ := previewTeamNewBrowser(t, authority, fixture, request)
	query := teamNewBrowserStartQuery(t, preview, preview.Request)
	digest, err := authority.signoffDigest(t.Context(), fixture.store, fixture.env, query, "credential-one")
	want := board.TeamCreateSignoffDigest("credential-one", preview.ActionID, preview.ConfirmationDigest)
	if err != nil || digest != want {
		t.Fatalf("challenge digest = %q, want %q, error = %v", digest, want, err)
	}
	changed := preview
	changed.ConfirmationDigest = strings.Repeat("0", 64)
	if _, err := authority.signoffDigest(t.Context(), fixture.store, fixture.env, teamNewBrowserStartQuery(t, changed, changed.Request), "credential-one"); err == nil {
		t.Fatal("changed confirmation received a challenge digest")
	}
	now := fixture.env.Now().Add(16 * time.Minute)
	fixture.env.Now = func() time.Time { return now }
	if _, err := authority.signoffDigest(t.Context(), fixture.store, fixture.env, query, "credential-one"); err == nil {
		t.Fatal("expired confirmation received a challenge digest")
	}
}

func TestTeamNewBrowserSignoffDigestRefusesWhenPasskeyNotRequired(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	authority := &teamNewBrowserAuthority{prepareDetailed: prepareTeamNewBrowserWithoutTrustQuestion}
	preview, _ := previewTeamNewBrowser(t, authority, fixture, request)
	_, err := authority.signoffDigest(t.Context(), fixture.store, fixture.env, teamNewBrowserStartQuery(t, preview, preview.Request), "credential-one")
	if err == nil {
		t.Fatal("passkey-free confirmation received a challenge digest")
	}
}

func TestTeamNewBrowserMultilineMissionPreviewsAndStarts(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	request.Mission = "Read the plan.\nThen report the result."
	applyCalls := 0
	authority := &teamNewBrowserAuthority{prepareDetailed: prepareTeamNewBrowserWithoutTrustQuestion}
	preview, result := previewTeamNewBrowser(t, authority, fixture, request)
	if result.Reason != "" {
		t.Fatalf("multiline Mission preview = %+v", result)
	}
	authority.apply = fakeTeamNewBrowserCommittedApply(preview, &applyCalls)
	if started := startTeamNewBrowser(t, authority, fixture, preview); started.Reason != "" || started.ID == "" || applyCalls != 1 {
		t.Fatalf("multiline Mission Start = %+v, Apply calls = %d", started, applyCalls)
	}
}

func TestTeamNewBrowserRefusesUnsafeDisplayText(t *testing.T) {
	for _, value := range []string{"line\rbreak", "tab\tbreak", "bidi\u202eoverride", "zero\u200bwidth"} {
		fixture, _, request := newTeamNewBrowserFixture(t)
		request.Mission = value
		authority := &teamNewBrowserAuthority{}
		_, result := previewTeamNewBrowser(t, authority, fixture, request)
		if result.Reason == "" {
			t.Fatalf("unsafe display value %q accepted", value)
		}
	}
	t.Run("name newline", func(t *testing.T) {
		fixture, _, request := newTeamNewBrowserFixture(t)
		request.Name = "alpha\nother"
		authority := &teamNewBrowserAuthority{}
		_, result := previewTeamNewBrowser(t, authority, fixture, request)
		if result.Reason == "" {
			t.Fatal("name newline accepted")
		}
	})
	t.Run("argv newline", func(t *testing.T) {
		fixture, _, request := newTeamNewBrowserFixture(t)
		authority := &teamNewBrowserAuthority{prepareDetailed: func(ctx context.Context, input launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
			prepared, details, err := launchapi.PrepareDetailed(ctx, input)
			prepared.Preview.Participants[0].Command.Argv[1] = "bad\nargument"
			return prepared, details, err
		}}
		_, result := previewTeamNewBrowser(t, authority, fixture, request)
		if result.Reason == "" {
			t.Fatal("argv newline accepted")
		}
	})
}

func TestTeamNewBrowserOwnerAnswerDispatchesPreviewAndStart(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	rawRequest, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	submit := ownerAnswer(t.Context(), fixture.store, fixture.env)
	result := submit(t.Context(), board.AnswerRequest{Action: board.ActionTeamCreatePreview, Payload: string(rawRequest)})
	if result.Reason != "" || !result.PasskeyRequired {
		t.Fatalf("owner Preview result = %+v", result)
	}
	var preview teamNewBrowserPreview
	if err := json.Unmarshal(result.Payload, &preview); err != nil {
		t.Fatal(err)
	}
	rawStart, err := json.Marshal(board.TeamCreateBrowserStart{Version: 1, ActionID: preview.ActionID, PreviewedAt: preview.PreviewedAt,
		ConfirmationDigest: preview.ConfirmationDigest, Request: preview.Request})
	if err != nil {
		t.Fatal(err)
	}
	started := submit(t.Context(), board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(rawStart)})
	if !started.PasskeyRequired || started.Reason == "" {
		t.Fatalf("owner Start result = %+v", started)
	}
	requireNoTeamNewBrowserReservation(t, fixture, preview)
}

func TestTeamNewBrowserAgentIdentityGets403OverHTTP(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	t.Setenv("CLAUDECODE", "1")
	rawRequest, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	startPayload, err := json.Marshal(board.TeamCreateBrowserStart{Version: 1, ActionID: fixture.answer.ActionID,
		PreviewedAt: fixture.env.Now().Format(time.RFC3339Nano), ConfirmationDigest: strings.Repeat("a", 64), Request: string(rawRequest)})
	if err != nil {
		t.Fatal(err)
	}
	queries := []board.AnswerRequest{
		{Action: board.ActionTeamCreatePreview, Payload: string(rawRequest)},
		{Action: board.ActionTeamCreate, ActionID: fixture.answer.ActionID, Payload: string(startPayload)},
	}
	live := board.Live{WriteToken: "fixture-write", Submit: ownerAnswer(t.Context(), fixture.store, fixture.env)}
	const host = "127.0.0.1:8080"
	for _, query := range queries {
		fields := map[string]string{"action": query.Action, "payload": query.Payload}
		if query.ActionID != "" {
			fields["action_id"] = query.ActionID
		}
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://"+host+"/read/actions", bytes.NewReader(body))
		req.Header.Set("Origin", "http://"+host)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-AMQ-Write-Token", live.WriteToken)
		response := httptest.NewRecorder()
		live.Handler("read", host).ServeHTTP(response, req)
		if response.Code != http.StatusForbidden {
			t.Fatalf("%s agent identity HTTP = %d, body = %s", query.Action, response.Code, response.Body.String())
		}
		var result board.AnswerResult
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Reason == "" || result.ID != "" {
			t.Fatalf("%s agent identity result = %+v, error = %v", query.Action, result, err)
		}
	}
}

func TestTeamNewBrowserRandomSourceFailureRefusesPreview(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	authority := &teamNewBrowserAuthority{random: func([]byte) (int, error) { return 0, errors.New("random unavailable") }}
	_, result := previewTeamNewBrowser(t, authority, fixture, request)
	if result.Reason == "" {
		t.Fatal("Preview succeeded without a confirmation secret")
	}
}

func TestTeamNewBrowserConcurrentStartReservesOnce(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	authority := &teamNewBrowserAuthority{prepareDetailed: prepareTeamNewBrowserWithoutTrustQuestion}
	preview, _ := previewTeamNewBrowser(t, authority, fixture, request)
	var mu sync.Mutex
	applyCalls := 0
	authority.apply = func(ctx context.Context, input launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		mu.Lock()
		applyCalls++
		mu.Unlock()
		return fakeTeamNewBrowserCommittedApply(preview, new(int))(ctx, input)
	}
	payload, err := json.Marshal(board.TeamCreateBrowserStart{Version: 1, ActionID: preview.ActionID, PreviewedAt: preview.PreviewedAt,
		ConfirmationDigest: preview.ConfirmationDigest, Request: preview.Request})
	if err != nil {
		t.Fatal(err)
	}
	query := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(payload)}
	results := make([]board.AnswerResult, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = authority.start(t.Context(), fixture.store, fixture.env, fixture.state, query)
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if applyCalls != 1 || results[0].Reason != "" || results[1].Reason != "" || results[0].ID == "" || results[0].ID != results[1].ID {
		t.Fatalf("concurrent Starts = %+v, Apply calls = %d", results, applyCalls)
	}
}
