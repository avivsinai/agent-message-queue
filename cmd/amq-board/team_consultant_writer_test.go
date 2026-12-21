package main

import (
	"bytes"
	"encoding/json"
	"fmt"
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
			{Type: "consultant", Harness: "pi", Model: "consultant-model"},
			{Type: "coder", Harness: "codex", Model: "coder-model"},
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
	if err != nil || !found || len(defaults.Seats) != 4 || defaults.Seats[1].Type != "consultant" || defaults.Seats[1].Model != "openai/gpt-5.5:high" || defaults.Seats[2].Harness != "agy" || defaults.Seats[3].Type != "coder" {
		t.Fatalf("consultant defaults = %+v, found=%t, err=%v", defaults, found, err)
	}
}

func TestTeamConsultantFleetAndDefaults(t *testing.T) {
	mixed := consultantWriterRequest()
	tests := []struct {
		name    string
		request board.TeamCreateRequest
		handles []string
		program string
		fixture string
	}{
		{name: "mixed", request: mixed, handles: []string{"alpha-lead", "alpha-consultant-1", "alpha-1", "alpha-2"}, program: "pi", fixture: "testdata/team_consultant_fleet.json"},
	}
	for _, harness := range []string{"claude", "codex", "pi", "agy"} {
		tests = append(tests, struct {
			name    string
			request board.TeamCreateRequest
			handles []string
			program string
			fixture string
		}{name: harness, request: board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: "tmux",
			Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "lead-model"}, {Type: "consultant", Harness: harness, Model: "consultant-model"}}},
			handles: []string{"alpha-lead", "alpha-consultant-1"}, program: harness})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			defaults := teamDefaults{Launcher: test.request.Launcher, Seats: test.request.Seats}
			gotRequest, err := teamNewRequest(teamNewOptions{coders: -1}, defaults, true, consultantWriterRepository(t.TempDir()))
			if err != nil || !slices.Equal(gotRequest.Seats, test.request.Seats) {
				t.Fatalf("inherited request = %+v, err=%v", gotRequest, err)
			}
			fleet, encoded, err := teamFleet(test.request, consultantWriterRepository(t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			if len(fleet.Consultants) != 1 || fleet.Consultants[0].N != 1 || fleet.Consultants[0].Program != test.program || fleet.Consultants[0].Model != "consultant-model" {
				t.Fatalf("consultant declaration = %+v", fleet.Consultants)
			}
			got := make([]string, 0, len(fleet.Agents))
			for _, agent := range fleet.Agents {
				got = append(got, agent.Handle)
			}
			if !slices.Equal(got, test.handles) {
				t.Fatalf("canonical handles = %v, want %v", got, test.handles)
			}
			if fleet.Agents[1].Worktree != nil || fleet.Agents[1].LaunchRole != "consultant" {
				t.Fatalf("consultant launch shape = %+v", fleet.Agents[1])
			}
			if test.fixture != "" {
				want, err := os.ReadFile(test.fixture)
				if err != nil || !bytes.Equal(encoded, want) {
					t.Fatalf("consultant fleet bytes differ from setup fixture: %v\n%s", err, encoded)
				}
			}
			for i := 2; i < len(fleet.Agents); i++ {
				path := fmt.Sprintf(".worktrees/%s-coder-%d", test.request.Name, i-1)
				if fleet.Agents[i].Worktree == nil || fleet.Agents[i].Worktree.Path != path {
					t.Fatalf("coder %d worktree = %+v", i, fleet.Agents[i].Worktree)
				}
			}
		})
	}
}

func TestTeamNewRequestReplacesAndClearsConsultants(t *testing.T) {
	request := consultantWriterRequest()
	defaults := teamDefaults{Launcher: request.Launcher, Seats: request.Seats}
	options := teamNewOptions{coders: -1, consultants: teamNewChoiceList{"agy:advice-model", "codex:second-advice-model"}, explicit: map[string]bool{"consultant": true}}
	got, err := teamNewRequest(options, defaults, true, consultantWriterRepository(t.TempDir()))
	if err != nil || len(got.Seats) != 5 || got.Seats[1].Harness != "agy" || got.Seats[2].Harness != "codex" || got.Seats[3].Type != "coder" || got.Seats[4].Type != "coder" {
		t.Fatalf("replacement request = %+v, err=%v", got, err)
	}
	got, err = teamNewRequest(teamNewOptions{coders: -1, consultants: teamNewChoiceList{"none"}, explicit: map[string]bool{"consultant": true}}, defaults, true, consultantWriterRepository(t.TempDir()))
	if err != nil || len(got.Seats) != 3 || got.Seats[1].Type != "coder" || got.Seats[2].Type != "coder" {
		t.Fatalf("cleared request = %+v, err=%v", got, err)
	}
	// Review finding: PR #2793 review found the mixed none/value error text ambiguous; team new now names the invalid combination.
	_, err = teamNewRequest(teamNewOptions{coders: -1, consultants: teamNewChoiceList{"none", "claude:x"}, explicit: map[string]bool{"consultant": true}}, defaults, true, consultantWriterRepository(t.TempDir()))
	if err == nil || !strings.Contains(err.Error(), "none cannot be combined with another consultant") {
		t.Fatalf("mixed none error = %v", err)
	}
}

func TestTeamNewRequestCoderCountKeepsConsultant(t *testing.T) {
	request := consultantWriterRequest()
	defaults := teamDefaults{Launcher: request.Launcher, Seats: []board.TeamCreateSeat{request.Seats[0], request.Seats[1], request.Seats[2]}}
	for _, coders := range []int{0, 1} {
		got, err := teamNewRequest(teamNewOptions{coders: coders}, defaults, true, consultantWriterRepository(t.TempDir()))
		if err != nil || len(got.Seats) != coders+2 || got.Seats[1].Type != "consultant" {
			t.Fatalf("--coders %d request = %+v, err=%v", coders, got, err)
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
	want := "Consultant: the lead is instructed to request advice only; the consultant can still edit files in /project."
	if !strings.Contains(out.String(), want) {
		t.Fatalf("preview lacks %q:\n%s", want, out.String())
	}
}

func TestTeamLeadBriefDelegatesConsultantAdvice(t *testing.T) {
	brief, err := teamLeadBrief(consultantWriterRequest(), board.TeamCoordinator{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"alpha-consultant-1", "design questions", "advice", "not approvals"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("lead brief lacks %q:\n%s", want, brief)
		}
	}
}

func TestTeamConsultantPreviewAndRecordUseCanonicalOrder(t *testing.T) {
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
	if !slices.Equal(gotTypes, []string{"lead", "consultant", "coder", "coder"}) ||
		!slices.Equal(gotHandles, []string{"alpha-lead", "alpha-consultant-1", "alpha-1", "alpha-2"}) {
		t.Fatalf("preview canonical order: types=%v handles=%v", gotTypes, gotHandles)
	}
	plan.SubjectDigest = "sha256:" + strings.Repeat("a", 64)
	record, err := committedTeamRecord(plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Coders) != 3 || record.Coders[0].Handle != "alpha-consultant-1" || record.Coders[0].Role != "consultant" ||
		record.Coders[0].Worktree != record.Repo || record.Coders[1].Handle != "alpha-1" || record.Coders[2].Handle != "alpha-2" {
		t.Fatalf("mixed Team record = %+v", record)
	}
	if err := team.EnsureRecord(fixture.base, record); err != nil {
		t.Fatal(err)
	}
	stored, err := team.List(fixture.base)
	if err != nil || len(stored) != 1 || stored[0].Coders[0].Role != "consultant" ||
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
}

func TestTeamNewBrowserConsultantRefused(t *testing.T) {
	fixture, _, request := newTeamNewBrowserFixture(t)
	request.Seats = slices.Insert(request.Seats, 1, board.TeamCreateSeat{Type: "consultant", Harness: "pi", Model: "openai/gpt-5.5:high"})
	rawRequest, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	const want = "the New team form cannot add consultants; use amq team new --consultant"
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

func TestTeamNewConsultantRealPrepareAndApply(t *testing.T) {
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
	if err != nil || len(stored) != 1 || len(stored[0].Coders) != 2 || stored[0].Coders[0].Role != "consultant" || stored[0].Coders[0].Worktree != stored[0].Repo {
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
