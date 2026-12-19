package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func consultantReaderRequest() board.TeamCreateRequest {
	return board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
		Seats: []board.TeamCreateSeat{
			{Type: "lead", Harness: "claude", Model: "lead-model"},
			{Type: "coder", Harness: "codex", Model: "coder-model"},
			{Type: "consultant", Harness: "pi", Model: "consultant-model"},
			{Type: "coder", Harness: "agy", Model: "coder-model"},
		}}
}

func consultantReaderRepository(project string) board.TeamRepository {
	return board.TeamRepository{Name: "demo", ProjectRoot: project, Base: "HEAD", Harness: "claude",
		Models: map[string]string{"lead": "lead-model", "coder": "coder-model", "consultant": "consultant-model"},
		HarnessModels: map[string]map[string]string{
			"codex": {"coder": "coder-model", "consultant": "consultant-model"},
			"pi":    {"consultant": "consultant-model"},
			"agy":   {"coder": "coder-model", "consultant": "consultant-model"},
		}, LauncherPreference: []string{"tmux", "commands"}}
}

func TestTeamConsultantAllocationAndFleetOrder(t *testing.T) {
	request := consultantReaderRequest()
	allocations, err := allocateTeamCreateSeats(request)
	if err != nil {
		t.Fatal(err)
	}
	wantHandles := []string{"alpha-lead", "alpha-1", "alpha-consultant-1", "alpha-2"}
	wantFleetIndexes := []int{0, 2, 1, 3}
	for i, allocation := range allocations {
		if allocation.RequestIndex != i || allocation.Handle != wantHandles[i] || allocation.FleetIndex != wantFleetIndexes[i] {
			t.Errorf("allocation %d = %+v", i, allocation)
		}
	}
	fleet, _, err := teamFleet(request, consultantReaderRepository(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	gotHandles := make([]string, 0, len(fleet.Agents))
	for _, agent := range fleet.Agents {
		gotHandles = append(gotHandles, agent.Handle)
	}
	if !slices.Equal(gotHandles, []string{"alpha-lead", "alpha-consultant-1", "alpha-1", "alpha-2"}) {
		t.Fatalf("normalized handles = %v", gotHandles)
	}
	if len(fleet.Consultants) != 1 || fleet.Consultants[0].N != 1 || fleet.Consultants[0].Program != "pi" || fleet.Consultants[0].Model != "consultant-model" {
		t.Fatalf("consultant declaration = %+v", fleet.Consultants)
	}
	if fleet.Agents[1].Worktree != nil || fleet.Agents[1].LaunchRole != "consultant" {
		t.Fatalf("derived consultant = %+v", fleet.Agents[1])
	}
}

func TestTeamConsultantFleetSupportsEveryHarness(t *testing.T) {
	for _, harness := range []string{"claude", "codex", "pi", "agy"} {
		t.Run(harness, func(t *testing.T) {
			request := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
				Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "lead-model"}, {Type: "consultant", Harness: harness, Model: "consultant-model"}}}
			fleet, _, err := teamFleet(request, consultantReaderRepository(t.TempDir()))
			if err != nil || len(fleet.Consultants) != 1 || fleet.Consultants[0].Program != harness {
				t.Fatalf("consultant fleet = %+v, %v", fleet, err)
			}
		})
	}
}

func TestTeamConsultantSavedPlanReadsButWriterIsClosed(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	writeTeamNewHostID(t)
	request := consultantReaderRequest()
	repository := consultantReaderRepository(fixture.project)
	plan, err := makeTeamCreatePlan(request, repository, fixture.store, fixture.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	rawPlan, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := decodeTeamCreatePlan(rawPlan, request, fixture.store)
	if err != nil || len(resumed.Fleet.Consultants) != 1 {
		t.Fatalf("saved consultant plan = %+v, %v", resumed.Fleet, err)
	}
	cfg, _ := loadConfig(fixture.project)
	prepareCalls := 0
	prepare := func(context.Context, launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, launchapi.PrepareDetails, error) {
		prepareCalls++
		return launchapi.PrepareResultV1{}, launchapi.PrepareDetails{}, nil
	}
	_, err = previewTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, cfg, request, repository, fixture.answer.ActionID, prepare)
	if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), "seat-type writer required") || prepareCalls != 0 {
		t.Fatalf("fresh consultant writer refusal = %v, prepare calls = %d", err, prepareCalls)
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	query := fixture.answer
	query.Payload = string(payload)
	if _, found, err := fixture.store.ReserveOwnerAction(query, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve: found=%t err=%v", found, err)
	}
	if err := teamSaveProgress(fixture.store, query, board.OwnerActionPending, board.OwnerActionPending, board.AnswerResult{ActionID: query.ActionID}, plan); err != nil {
		t.Fatal(err)
	}
	_, err = previewSavedTeamCreate(t.Context(), fixture.store, fixture.env, query.ActionID, request.Mission, prepare)
	if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), "seat-type writer required") || prepareCalls != 0 {
		t.Fatalf("saved consultant writer refusal = %v, prepare calls = %d", err, prepareCalls)
	}
	applyCalls := 0
	result := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, query, newTeamTestOperations(t, fixture.base, false, &applyCalls), nil)
	if !strings.Contains(result.Reason, "seat-type writer required") || applyCalls != 0 {
		t.Fatalf("saved consultant submit = %+v, apply calls = %d", result, applyCalls)
	}
}

func TestTeamConsultantDefaultsCannotBecomeCoders(t *testing.T) {
	request := consultantReaderRequest()
	raw, err := json.Marshal(teamDefaults{Launcher: "tmux", Seats: request.Seats})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "team-defaults.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(path)
	if err != nil || !found || len(defaults.Seats) != 4 || defaults.Seats[2].Type != "consultant" {
		t.Fatalf("consultant defaults = %+v, found=%t, err=%v", defaults, found, err)
	}
	_, err = teamNewRequest(teamNewOptions{coders: -1}, defaults, true, consultantReaderRepository(t.TempDir()))
	if exitcode.GetExitCode(err) != 6 || !strings.Contains(err.Error(), "seat-type writer required") {
		t.Fatalf("consultant defaults error = %v", err)
	}
}

func TestTeamConsultantTrustAndRecordUseRequestOrder(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	writeTeamNewHostID(t)
	request := consultantReaderRequest()
	plan, err := makeTeamCreatePlan(request, consultantReaderRepository(fixture.project), fixture.store, fixture.env.Now())
	if err != nil {
		t.Fatal(err)
	}
	plan.Launcher = request.Launcher
	prepareRequest, err := teamPrepareRequest(plan, fixture.store, fixture.env)
	if err != nil {
		t.Fatal(err)
	}
	prepared, detailed, err := fakeTeamNewPrepare(fixture.project)(t.Context(), prepareRequest)
	if err != nil {
		t.Fatal(err)
	}
	_, seats, err := teamNewTrustFacts(plan, request, prepared, detailed)
	if err != nil {
		t.Fatal(err)
	}
	gotTypes := make([]string, 0, len(seats))
	gotHandles := make([]string, 0, len(seats))
	for _, seat := range seats {
		gotTypes = append(gotTypes, seat.Type)
		gotHandles = append(gotHandles, seat.Handle)
	}
	if !slices.Equal(gotTypes, []string{"lead", "coder", "consultant", "coder"}) ||
		!slices.Equal(gotHandles, []string{"alpha-lead", "alpha-1", "alpha-consultant-1", "alpha-2"}) {
		t.Fatalf("preview request order: types=%v handles=%v", gotTypes, gotHandles)
	}
	plan.SubjectDigest = "sha256:" + strings.Repeat("a", 64)
	record, err := committedTeamRecord(plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Coders) != 3 || record.Coders[0].Handle != "alpha-1" || record.Coders[1].Handle != "alpha-consultant-1" ||
		record.Coders[1].Role != "consultant" || record.Coders[1].Worktree != record.Repo || record.Coders[2].Handle != "alpha-2" {
		t.Fatalf("mixed Team record = %+v", record)
	}
	if err := team.EnsureRecord(fixture.base, record); err != nil {
		t.Fatal(err)
	}
	stored, err := team.List(fixture.base)
	if err != nil || len(stored) != 1 || stored[0].Coders[1].Role != "consultant" ||
		stored[0].Coders[2].Worktree != filepath.Join(record.Repo, ".worktrees", "alpha-coder-2") {
		t.Fatalf("stored Team record = %+v, %v", stored, err)
	}
	plan.Request.Seats[0].Type = "coder"
	if _, err := committedTeamRecord(plan); err == nil {
		t.Fatal("invalid allocation returned no error")
	}
}
