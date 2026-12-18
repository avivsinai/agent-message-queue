package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestTeamFleetSchema2EnablesRecovery(t *testing.T) {
	repository := board.TeamRepository{ProjectRoot: t.TempDir(), Harness: "claude", Models: map[string]string{"standard": "model-coder"},
		HarnessModels: map[string]map[string]string{"codex": {"gpt": "gpt-5.5"}}}
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "mixed", Seats: []board.TeamCreateSeat{
		{Type: "lead", Harness: "codex", Model: "gpt-5.5"}, {Type: "coder", Harness: "claude", Model: "model-coder"},
	}}
	fleet, encoded, err := teamFleet(request, repository)
	if err != nil {
		t.Fatal(err)
	}
	if !fleet.RecoverExitedSeats || !bytes.Contains(encoded, []byte(`"recover_exited_seats": true`)) {
		t.Fatalf("schema-2 team declaration recovery = %t, %s", fleet.RecoverExitedSeats, encoded)
	}
}

func TestTeamCreateSchemaTwoSavedActionResumesWithWriterGateOff(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	raw, err := os.ReadFile(filepath.Join("testdata", "team_create_schema2_launch_prepared.json"))
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.NewReplacer("@BASE@", fixture.base, "@PROJECT@", fixture.project).Replace(string(raw)))
	var golden struct {
		Payload string          `json:"payload"`
		Plan    json.RawMessage `json:"plan"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	request, err := board.DecodeTeamCreatePayload(golden.Payload)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := decodeTeamCreatePlan(golden.Plan, request, fixture.store)
	if err != nil {
		t.Fatal(err)
	}
	query := fixture.answer
	query.Payload = golden.Payload
	if _, found, err := fixture.store.ReserveOwnerAction(query, teamLaunchPrepared); err != nil || found {
		t.Fatalf("reserve golden: found=%t err=%v", found, err)
	}
	result := board.AnswerResult{ActionID: query.ActionID, Session: request.Name}
	if err := teamSaveProgress(fixture.store, query, teamLaunchPrepared, teamLaunchPrepared, result, plan); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureRootDirs(plan.SessionRoot); err != nil {
		t.Fatal(err)
	}
	handles := make([]string, 0, len(plan.Fleet.Agents))
	for _, agent := range plan.Fleet.Agents {
		handles = append(handles, agent.Handle)
	}
	if _, err := provisionTeamTestRoster(plan.SessionRoot, handles); err != nil {
		t.Fatal(err)
	}
	query.Item, query.Option = plan.Choices[0].ActionID, string(launchapi.DecisionAcceptDegraded)
	operations := newTeamTestOperationsForRecovery(t, fixture.base, true, &fixture.applyCall, false)
	result = submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, query, operations, func(context.Context) bool { return true })
	saved, found, err := fixture.store.LookupOwnerAction(query)
	if err != nil || !found || saved.State != teamComplete || result.ID != "message-one" {
		t.Fatalf("gate-off schema-2 resume = %+v, saved = %+v, found=%t, err=%v", result, saved, found, err)
	}
	stored, err := team.List(fixture.base)
	if err != nil || len(stored) != 1 || len(stored[0].Coders) != 3 {
		t.Fatalf("schema-2 Team record = %+v, %v", stored, err)
	}
	for i, want := range []string{"codex", "pi", "claude"} {
		if stored[0].Coders[i].Program != want {
			t.Fatalf("coder %d program = %q, want %q", i, stored[0].Coders[i].Program, want)
		}
	}
	scope := board.OwnerModelChange{Session: "alpha", Handle: "alpha-1", Lead: "coordinator",
		IdentityObservedAt: "2026-01-01T00:00:00Z", RecordCreatedUTC: "2026-01-01T00:00:00Z"}
	if _, found, err := fixture.store.FindOwnerCoderRemoval(scope); err != nil || found {
		t.Fatalf("schema-2 team create blocked coder removal: found=%t err=%v", found, err)
	}
}

func TestSavedTeamPlanAllowsEmptyProjectedModels(t *testing.T) {
	for _, schemaVersion := range []int{1, 2} {
		t.Run(fmt.Sprintf("schema_%d", schemaVersion), func(t *testing.T) {
			fixture := newTeamCreateTestEnvWithMode(t, "")
			repository := board.TeamRepository{Name: "demo", ProjectRoot: fixture.project, Base: "HEAD", Harness: "claude",
				Models: map[string]string{"standard": "model-coder"}, LauncherPreference: []string{"tmux", "commands"}}
			request := fixture.request
			request.Coders = []board.TeamCreateCoder{}
			if schemaVersion == 2 {
				request = board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
					Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "codex", Model: "gpt-5.5"}, {Type: "coder", Harness: "codex", Model: "gpt-5.5"}}}
				repository.HarnessModels = map[string]map[string]string{"codex": {"gpt": "gpt-5.5"}}
			}
			plan, err := makeTeamCreatePlan(request, repository, fixture.store, fixture.env.Now())
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Repository.Models) != 0 {
				t.Fatalf("projected models = %v, want empty", plan.Repository.Models)
			}
			payload, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			query := fixture.answer
			query.Payload = string(payload)
			if _, replay, err := fixture.store.ReserveOwnerAction(query, board.OwnerActionPending); err != nil || replay {
				t.Fatalf("reserve: replay=%t err=%v", replay, err)
			}
			if err := teamSaveProgress(fixture.store, query, board.OwnerActionPending, teamSessionCreating, board.AnswerResult{ActionID: query.ActionID}, plan); err != nil {
				t.Fatal(err)
			}
			saved, found, err := fixture.store.LookupOwnerAction(query)
			if err != nil || !found {
				t.Fatalf("lookup: found=%t err=%v", found, err)
			}
			if _, err := decodeTeamCreatePlan(saved.Payload, request, fixture.store); err != nil {
				t.Fatalf("real saved plan cannot resume: %v", err)
			}
		})
	}
}

func TestTeamCreateSchemaOneRefusesAgyRootBeforeReserve(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	repository := board.TeamRepository{Name: "demo", ProjectRoot: fixture.project, Harness: "agy", Models: map[string]string{"pro": "gemini-3-pro"}, LauncherPreference: []string{"tmux", "commands"}}
	rawConfig, err := json.Marshal(map[string]any{"team": map[string]any{"roots": []board.TeamRepository{repository}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".amq", "board.json"), rawConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	request := fixture.request
	request.Coders = []board.TeamCreateCoder{{Model: "pro"}}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	query := fixture.answer
	query.Payload = string(payload)
	applyCalls := 0
	result := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, query, newTeamTestOperations(t, fixture.base, false, &applyCalls), func(context.Context) bool { return true })
	if result.Reason != `harness "agy" is not supported` {
		t.Fatalf("schema-1 agy result = %+v", result)
	}
	if _, found, err := fixture.store.LookupOwnerAction(query); err != nil || found {
		t.Fatalf("schema-1 agy action reserved: found=%t err=%v", found, err)
	}
}

func TestTeamCreateSchemaTwoBoardRefusesBeforeReserve(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
		Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "model-coder"}}}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	query := fixture.answer
	query.Payload = string(payload)
	applyCalls := 0
	operations := newTeamTestOperations(t, fixture.base, false, &applyCalls)
	result := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, query, operations, nil)
	if !strings.Contains(result.Reason, "run amq team new") || applyCalls != 0 {
		t.Fatalf("schema-2 board result = %+v, apply calls = %d", result, applyCalls)
	}
	if _, found, err := fixture.store.LookupOwnerAction(query); err != nil || found {
		t.Fatalf("schema-2 board action reserved: found=%t err=%v", found, err)
	}
}

func TestTeamCreateSchemaTwoPrepareUsesOnlyDeclaredModelArguments(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
		Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "codex", Model: "gpt-5.5"}, {Type: "coder", Harness: "pi", Model: "openai/gpt-5.5:high"}}}
	repository := fixture.plan.Repository
	repository.HarnessModels = map[string]map[string]string{"codex": {"gpt": "gpt-5.5"}, "pi": {"gpt": "openai/gpt-5.5:high"}}
	plan, err := makeTeamCreatePlan(request, repository, fixture.store, fixture.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	plan.Launcher = "tmux"
	prepared, err := teamPrepareRequest(plan, fixture.store, fixture.env)
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.Intent.Participants) != len(request.Seats) {
		t.Fatalf("participants = %d", len(prepared.Intent.Participants))
	}
	for i, participant := range prepared.Intent.Participants {
		seat := request.Seats[i]
		if participant.Executable != seat.Harness || !reflect.DeepEqual(participant.Args, []string{"--model", seat.Model}) ||
			participant.Wrapper != nil || participant.InitialInput != nil || len(participant.EnvOverlay) != 0 {
			t.Fatalf("seat %s has undeclared authority: %+v", seat.Type, participant)
		}
	}
}

func TestTeamCreateSchemaOnePlanMatchesReleasedGoldenExceptRecovery(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	raw, err := os.ReadFile(filepath.Join("testdata", "team_create_schema1_plan_v279.json"))
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.NewReplacer("@BASE@", fixture.base, "@PROJECT@", fixture.project).Replace(string(raw)))
	var golden struct {
		Plan json.RawMessage `json:"plan"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	repository := fixture.plan.Repository
	repository.HarnessModels = map[string]map[string]string{"codex": {"unused": "gpt-5.5"}}
	plan, err := makeTeamCreatePlan(fixture.request, repository, fixture.store, fixture.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	plan.Launcher = "tmux"
	if !plan.Fleet.RecoverExitedSeats || !bytes.Contains(plan.FleetData, []byte(`"recover_exited_seats": true`)) {
		t.Fatalf("new schema-1 plan did not enable recovery: %+v", plan.Fleet)
	}
	_, plan.FleetData, err = legacyTeamFleet(fixture.request, repository)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, golden.Plan); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, compact.Bytes()) {
		t.Fatalf("schema-1 plan differs beyond recovery encoding\nactual: %s\nwant: %s", actual, compact.Bytes())
	}
}

func TestTeamCreateSchemaTwoSnapshotWithinJournalLimit(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	repository := fixture.plan.Repository
	repository.Models = map[string]string{}
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "a123456789012345678901234567890123456789", Repository: "demo", Mission: strings.Repeat("m", 4000), Launcher: "tmux"}
	for i := 0; i < 7; i++ {
		model := fmt.Sprintf("m%d", i) + strings.Repeat("x", 126)
		repository.Models[fmt.Sprintf("a%d", i)+strings.Repeat("y", 62)] = model
		kind := "coder"
		if i == 0 {
			kind = "lead"
		}
		request.Seats = append(request.Seats, board.TeamCreateSeat{Type: kind, Harness: "claude", Model: model})
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := board.DecodeTeamCreatePayload(string(payload)); err != nil {
		t.Fatal(err)
	}
	plan, err := makeTeamCreatePlan(request, repository, fixture.store, fixture.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	plan.Launcher = "tmux"
	plan.SessionRootID = "child-tree-id"
	plan.SetupDigest = "sha256:" + strings.Repeat("a", 64)
	plan.SubjectDigest = "sha256:" + strings.Repeat("4", 64)
	plan.Choices = []board.TeamCreateChoice{{ActionID: "sha256:" + strings.Repeat("2", 64), Kind: "unsupported_capability", ReasonCode: "provider_capability_missing", AllowedDecisions: []string{"accept_degraded", "abort"}}}
	raw, err := json.Marshal(plan)
	if err != nil || len(raw) > 16<<10 {
		t.Fatalf("maximum schema-2 snapshot is %d bytes, %v", len(raw), err)
	}
}

func TestTeamFleetSchemaTwoAgySeats(t *testing.T) {
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "mixed", Repository: "demo", Mission: "Read.", Launcher: "tmux",
		Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "agy", Model: "gemini-3-pro"}, {Type: "coder", Harness: "agy", Model: "gemini-3-flash"}}}
	repository := board.TeamRepository{Name: "demo", Harness: "agy", Models: map[string]string{"pro": "gemini-3-pro", "flash": "gemini-3-flash"}, LauncherPreference: []string{"tmux", "commands"}}
	fleet, _, err := teamFleet(request, teamActionRepository(request, repository))
	if err != nil {
		t.Fatal(err)
	}
	if len(fleet.Agents) != 2 {
		t.Fatalf("agy fleet = %+v", fleet.Agents)
	}
	for i, want := range []string{"gemini-3-pro", "gemini-3-flash"} {
		agent := fleet.Agents[i]
		if agent.Command[0] != "agy" || agent.Command[1] != "--model" || agent.Command[2] != want {
			t.Fatalf("agy agent %d command = %v", i, agent.Command)
		}
		if err := internallaunch.ValidateCommittedConfig(internallaunch.NewAgyAdapter("agy"), internallaunch.CommittedConfigRequest{Args: agent.Command[1:]}); err != nil {
			t.Fatalf("agy adapter rejects fleet command %v: %v", agent.Command, err)
		}
	}
}

func TestTeamFleetSchemaTwoUsesSeatHarnessAndLauncher(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "mixed", Repository: "demo", Mission: "Read.", Launcher: "ghostty",
		Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}}}
	repository := board.TeamRepository{Name: "demo", ProjectRoot: fixture.project, Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"}, LauncherPreference: []string{"tmux", "commands"}}
	if _, err := makeTeamCreatePlan(request, repository, fixture.store, fixture.env.Now()); err == nil || !strings.Contains(err.Error(), "launcher") {
		t.Fatalf("untrusted launcher error = %v", err)
	}
}

func TestTeamFleetSchemaTwoUsesTrustedLauncherAndConfiguredFallback(t *testing.T) {
	request := board.TeamCreateRequest{SchemaVersion: 2, Name: "mixed", Repository: "demo", Mission: "Read.", Launcher: "ghostty",
		Seats: []board.TeamCreateSeat{
			{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"},
			{Type: "coder", Harness: "codex", Model: "gpt-5.5"},
			{Type: "coder", Harness: "codex", Model: "gpt-5.4"},
		}}
	repository := board.TeamRepository{Name: "demo", Harness: "claude", Models: map[string]string{"opus": "claude-opus-5-5"},
		HarnessModels: map[string]map[string]string{"codex": {"gpt": "gpt-5.5", "older": "gpt-5.4"}}, LauncherPreference: []string{"tmux", "ghostty", "commands"}}
	resolved := teamActionRepository(request, repository)
	fleet, _, err := teamFleet(request, resolved)
	if err != nil {
		t.Fatal(err)
	}
	if len(fleet.Agents) != 3 || fleet.Agents[0].Command[0] != "claude" || fleet.Agents[1].Command[0] != "codex" || fleet.Agents[1].Command[2] != "gpt-5.5" || fleet.Agents[2].Command[2] != "gpt-5.4" {
		t.Fatalf("schema-2 agents = %+v", fleet.Agents)
	}
	if strings.Join(resolved.LauncherPreference, ",") != "ghostty,tmux,commands" {
		t.Fatalf("schema-2 launcher preference = %v", resolved.LauncherPreference)
	}
}
