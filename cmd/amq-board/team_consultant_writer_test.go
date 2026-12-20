package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func consultantWriterRequest() board.TeamCreateRequest {
	return board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
		Seats: []board.TeamCreateSeat{
			{Type: "lead", Harness: "claude", Model: "lead-model"},
			{Type: "coder", Harness: "codex", Model: "coder-model"},
			{Type: "consultant", Harness: "pi", Model: "consultant-model"},
			{Type: "coder", Harness: "agy", Model: "coder-model"},
		}}
}

func consultantWriterRepository(project string) board.TeamRepository {
	return board.TeamRepository{Name: "demo", ProjectRoot: project, Base: "HEAD", Harness: "claude",
		Models: map[string]string{"lead": "lead-model", "coder": "coder-model", "consultant": "consultant-model"},
		HarnessModels: map[string]map[string]string{
			"codex": {"coder": "coder-model", "consultant": "consultant-model"},
			"pi":    {"consultant": "consultant-model"},
			"agy":   {"coder": "coder-model", "consultant": "consultant-model"},
		}, LauncherPreference: []string{"tmux", "commands"}}
}

func TestTeamDefaultsConsultantRoundTrip(t *testing.T) {
	clearTeamOwnerEnvironment(t)
	t.Setenv("HOME", t.TempDir())
	var stdout bytes.Buffer
	if err := runTeamDefaults([]string{"--lead", "claude:lead-model", "--coders", "1:codex:coder-model", "--consultant", "pi:openai/gpt-5.5:high", "--consultant", "agy:advice-model", "--launcher", "tmux"}, &stdout); err != nil {
		t.Fatal(err)
	}
	path, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(path)
	if err != nil || !found || len(defaults.Seats) != 4 || defaults.Seats[2].Type != "consultant" || defaults.Seats[2].Model != "openai/gpt-5.5:high" || defaults.Seats[3].Harness != "agy" {
		t.Fatalf("consultant defaults = %+v, found=%t, err=%v", defaults, found, err)
	}
}

func TestTeamNewRequestInheritsConsultantDefaults(t *testing.T) {
	request := consultantWriterRequest()
	defaults := teamDefaults{Launcher: request.Launcher, Seats: request.Seats}
	got, err := teamNewRequest(teamNewOptions{coders: -1}, defaults, true, consultantWriterRepository(t.TempDir()))
	want := []board.TeamCreateSeat{request.Seats[0], request.Seats[1], request.Seats[3], request.Seats[2]}
	if err != nil || !slices.Equal(got.Seats, want) {
		t.Fatalf("inherited request = %+v, want seats %+v, err=%v", got, want, err)
	}
}

func TestTeamConsultantFleetNormalizesByHandle(t *testing.T) {
	fleet, _, err := teamFleet(consultantWriterRequest(), consultantWriterRepository(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if len(fleet.Consultants) != 1 || fleet.Consultants[0].N != 1 || fleet.Consultants[0].Program != "pi" || fleet.Consultants[0].Model != "consultant-model" {
		t.Fatalf("consultant declaration = %+v", fleet.Consultants)
	}
	got := make([]string, 0, len(fleet.Agents))
	for _, agent := range fleet.Agents {
		got = append(got, agent.Handle)
	}
	want := []string{"alpha-lead", "alpha-consultant-1", "alpha-1", "alpha-2"}
	if !slices.Equal(got, want) {
		t.Fatalf("normalized handles = %v, want %v", got, want)
	}
	if fleet.Agents[1].Worktree != nil || fleet.Agents[1].LaunchRole != "consultant" {
		t.Fatalf("consultant launch shape = %+v", fleet.Agents[1])
	}
	for i, path := range []string{"", "", filepath.Join(".worktrees", "alpha-coder-1"), filepath.Join(".worktrees", "alpha-coder-2")} {
		if i > 1 && (fleet.Agents[i].Worktree == nil || fleet.Agents[i].Worktree.Path != filepath.ToSlash(path)) {
			t.Fatalf("coder %d worktree = %+v", i, fleet.Agents[i].Worktree)
		}
	}
}

func TestTeamNewPreviewExplainsConsultantAuthority(t *testing.T) {
	preview := teamNewPreview{ProjectRoot: "/project", Request: consultantWriterRequest(), Seats: []teamNewSeatPreview{{
		Type: "consultant", Handle: "alpha-consultant-1", Harness: "pi", Model: "consultant-model", Argv: []string{"pi", "--model", "consultant-model"}, Cwd: "/project",
	}}}
	var out bytes.Buffer
	if err := printTeamNewPreview(&out, preview); err != nil {
		t.Fatal(err)
	}
	want := "Consultant: advice only by instruction; it can still edit files in /project."
	if !strings.Contains(out.String(), want) {
		t.Fatalf("preview lacks %q:\n%s", want, out.String())
	}
}

func TestTeamLeadBriefDelegatesConsultantAdvice(t *testing.T) {
	brief := teamLeadBrief(consultantWriterRequest(), board.TeamCoordinator{})
	for _, want := range []string{"alpha-consultant-1", "design questions", "advice", "not approvals"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("lead brief lacks %q:\n%s", want, brief)
		}
	}
}

func TestTeamNewRequestReplacesAndClearsConsultants(t *testing.T) {
	request := consultantWriterRequest()
	defaults := teamDefaults{Launcher: request.Launcher, Seats: request.Seats}
	options := teamNewOptions{coders: -1, consultants: teamNewChoiceList{"agy:advice-model", "codex:second-advice-model"}}
	got, err := teamNewRequest(options, defaults, true, consultantWriterRepository(t.TempDir()))
	if err != nil || len(got.Seats) != 5 || got.Seats[3].Harness != "agy" || got.Seats[4].Harness != "codex" || got.Seats[1].Type != "coder" || got.Seats[2].Type != "coder" {
		t.Fatalf("replacement request = %+v, err=%v", got, err)
	}
	got, err = teamNewRequest(teamNewOptions{coders: -1, consultants: teamNewChoiceList{"none"}}, defaults, true, consultantWriterRepository(t.TempDir()))
	if err != nil || len(got.Seats) != 3 || got.Seats[1].Type != "coder" || got.Seats[2].Type != "coder" {
		t.Fatalf("cleared request = %+v, err=%v", got, err)
	}
	for _, values := range []teamNewChoiceList{{"model-without-harness"}, {"none", "pi:model"}, {"pi:one", "pi:two", "pi:three", "pi:four", "pi:five"}} {
		if _, err := teamNewRequest(teamNewOptions{coders: -1, consultants: values}, defaults, true, consultantWriterRepository(t.TempDir())); err == nil {
			t.Fatalf("invalid consultant values %v were accepted", values)
		}
	}
}

func TestTeamNewRequestCoderCountKeepsConsultant(t *testing.T) {
	request := consultantWriterRequest()
	defaults := teamDefaults{Launcher: request.Launcher, Seats: []board.TeamCreateSeat{request.Seats[0], request.Seats[1], request.Seats[2]}}
	for _, coders := range []int{0, 1} {
		got, err := teamNewRequest(teamNewOptions{coders: coders}, defaults, true, consultantWriterRepository(t.TempDir()))
		if err != nil || len(got.Seats) != coders+2 || got.Seats[len(got.Seats)-1].Type != "consultant" {
			t.Fatalf("--coders %d request = %+v, err=%v", coders, got, err)
		}
	}
}

func TestTeamConsultantPreviewAndRecordUseRequestOrder(t *testing.T) {
	fixture := newTeamCreateTestEnvWithMode(t, "")
	writeTeamNewHostID(t)
	request := consultantWriterRequest()
	plan, err := makeTeamCreatePlan(request, consultantWriterRepository(fixture.project), fixture.store, fixture.env.Now())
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
	rawPlan, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := decodeTeamCreatePlan(rawPlan, request, fixture.store)
	if err != nil || len(resumed.Fleet.Consultants) != 1 {
		t.Fatalf("saved consultant plan = %+v, %v", resumed.Fleet, err)
	}
	plan.Fleet.Agents[1].Handle = "wrong-handle"
	if _, _, err := teamNewTrustFacts(plan, request, prepared, detailed); err == nil {
		t.Fatal("participant handle mismatch was accepted")
	}
	plan.Fleet.Agents[1].Handle = "alpha-consultant-1"
	plan.Fleet.Agents[1].LaunchRole = ""
	if _, err := committedTeamRecord(plan); err == nil {
		t.Fatal("consultant role mismatch was accepted")
	}
}

func TestTeamConsultantFleetSupportsEveryHarness(t *testing.T) {
	for _, harness := range []string{"claude", "codex", "pi", "agy"} {
		t.Run(harness, func(t *testing.T) {
			request := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
				Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "lead-model"}, {Type: "consultant", Harness: harness, Model: "consultant-model"}}}
			fleet, _, err := teamFleet(request, consultantWriterRepository(t.TempDir()))
			if err != nil || len(fleet.Consultants) != 1 || fleet.Consultants[0].Program != harness {
				t.Fatalf("consultant fleet = %+v, %v", fleet, err)
			}
			if len(fleet.Agents) != 2 || fleet.Agents[1].Command[0] != harness || fleet.Agents[1].Command[2] != "consultant-model" || fleet.Agents[1].Worktree != nil {
				t.Fatalf("consultant agent = %+v", fleet.Agents[1])
			}
		})
	}
}

func TestTeamNewActionIDRejectsConsultantChanges(t *testing.T) {
	err := runTeamNewWithHooks(teamNewOptions{actionID: "A-01234567-0123456789ab", coders: -1,
		consultants: teamNewChoiceList{"pi:model"}, explicit: map[string]bool{"consultant": true}}, strings.NewReader(""), &bytes.Buffer{}, nil, quietTeamNewHooks(t))
	if err == nil || !strings.Contains(err.Error(), "uses the saved request") {
		t.Fatalf("consultant resume change error = %v", err)
	}
}

func TestTeamNewBrowserConsultantRefused(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	request.Seats = append(request.Seats, board.TeamCreateSeat{Type: "consultant", Harness: "pi", Model: "openai/gpt-5.5:high"})
	rawRequest, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	const want = "consultant seats in a new team need the writer, which ships separately"
	authority := &teamNewBrowserAuthority{}
	_, result := previewTeamNewBrowser(t, authority, fixture, request)
	if result.Reason != want {
		t.Fatalf("browser Preview reason = %q, want %q", result.Reason, want)
	}
	preview := teamNewBrowserPreview{ActionID: fixture.answer.ActionID, PreviewedAt: fixture.env.Now().Format(time.RFC3339Nano),
		ConfirmationDigest: strings.Repeat("a", 64), Request: string(rawRequest)}
	started := startTeamNewBrowserRequest(t, authority, fixture, preview, string(rawRequest))
	if started.Reason != want {
		t.Fatalf("browser Start reason = %q, want %q", started.Reason, want)
	}
	_, err = authority.signoffDigest(t.Context(), fixture.store, fixture.env, teamNewBrowserStartQuery(t, preview, string(rawRequest)), "credential")
	if err == nil || err.Error() != want {
		t.Fatalf("browser sign-off error = %v, want %q", err, want)
	}
	body, err := json.Marshal(map[string]string{"action": board.ActionTeamCreatePreview, "payload": string(rawRequest)})
	if err != nil {
		t.Fatal(err)
	}
	const host = "127.0.0.1:8080"
	httpRequest := httptest.NewRequest(http.MethodPost, "http://"+host+"/read/actions", bytes.NewReader(body))
	httpRequest.Header.Set("Origin", "http://"+host)
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("X-AMQ-Write-Token", "fixture-write")
	response := httptest.NewRecorder()
	live := board.Live{WriteToken: "fixture-write", Submit: ownerAnswer(t.Context(), fixture.store, fixture.env)}
	live.Handler("read", host).ServeHTTP(response, httpRequest)
	var posted board.AnswerResult
	if err := json.Unmarshal(response.Body.Bytes(), &posted); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusConflict || posted.Reason != want || posted.ID != "" {
		t.Fatalf("consultant Preview POST = %d, %+v", response.Code, posted)
	}
}

func TestTeamNewConsultantRealPrepareMatchesAcrossSetupAndSubmit(t *testing.T) {
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	var defaultsOutput bytes.Buffer
	if err := runTeamDefaults([]string{"--lead", "claude:claude-opus-5-5", "--coders", "1:codex:gpt-5.5",
		"--consultant", "pi:openai/gpt-5.5:high", "--launcher", "tmux"}, &defaultsOutput); err != nil {
		t.Fatal(err)
	}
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
	query := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(payload)}
	if _, found, err := fixture.store.ReserveOwnerAction(query, board.OwnerActionPending); err != nil || found {
		t.Fatalf("reserve found=%t err=%v", found, err)
	}
	applyCalls := 0
	operations := newTeamTestOperations(t, fixture.base, false, &applyCalls)
	operations.expectedTrust = &preview.Expected
	operations.prepareDetailed = launchapi.PrepareDetailed
	operations.apply = fakeTeamNewCommittedApply(preview.Plan, &applyCalls)
	result := continueTeamCreate(t.Context(), fixture.store, fixture.env, board.OwnerActionRecord{State: board.OwnerActionPending}, query, preview.Plan, operations)
	if result.Reason != "" || result.Indeterminate || result.ID == "" || applyCalls != 1 {
		t.Fatalf("consultant creation result = %+v, apply calls = %d", result, applyCalls)
	}
	stored, err := team.List(fixture.base)
	if err != nil || len(stored) != 1 || len(stored[0].Coders) != 2 || stored[0].Coders[1].Role != "consultant" || stored[0].Coders[1].Worktree != stored[0].Repo {
		t.Fatalf("launched consultant record = %+v, %v", stored, err)
	}
	sendCount, err := os.ReadFile(teamTestEvidence("send-count"))
	if err != nil || string(sendCount) != "1" {
		t.Fatalf("Mission send count = %q, err=%v", sendCount, err)
	}
	mission, err := os.ReadFile(teamTestEvidence("mission"))
	if err != nil || !strings.Contains(string(mission), "alpha-consultant-1") {
		t.Fatalf("lead Mission lacks consultant instruction: %q, %v", mission, err)
	}
}
