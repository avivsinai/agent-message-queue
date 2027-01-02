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

func TestTeamFleetDeclaresSeatLaunchRoles(t *testing.T) {
	repository := board.TeamRepository{ProjectRoot: t.TempDir(), Harness: "claude", Models: map[string]string{"standard": "model-coder"},
		HarnessModels: map[string]map[string]string{"codex": {"gpt": "gpt-5.5"}}}
	tests := []struct {
		name    string
		request board.TeamCreateRequest
	}{
		// Review finding: schema-1 team create saved no lead or coder roles.
		{name: "schema 1", request: board.TeamCreateRequest{Name: "alpha", Coders: []board.TeamCreateCoder{{Model: "standard"}, {Model: "standard"}}}},
		// Review finding: schema-2 team create saved no lead or coder roles.
		{name: "schema 2", request: board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Seats: []board.TeamCreateSeat{
			{Type: "lead", Harness: "codex", Model: "gpt-5.5"},
			{Type: "coder", Harness: "claude", Model: "model-coder"},
			{Type: "coder", Harness: "claude", Model: "model-coder"},
		}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fleet, encoded, err := teamFleet(test.request, repository)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := internallaunch.ParseProjectConfig(filepath.Join(repository.ProjectRoot, ".amq", "launch.json"), encoded)
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range []string{"lead", "coder", "coder"} {
				if fleet.Agents[i].LaunchRole != want || parsed.Agents[i].LaunchRole != want {
					t.Errorf("agent %d roles = %q in memory, %q saved; want %q", i, fleet.Agents[i].LaunchRole, parsed.Agents[i].LaunchRole, want)
				}
			}
		})
	}
}

func TestTeamCreateSchemaTwoSavedActionContinuesToCompletion(t *testing.T) {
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
	saved, found, err := fixture.store.LookupOwnerAction(query)
	if err != nil || !found {
		t.Fatalf("saved golden: found=%t err=%v", found, err)
	}
	// Post-merge audit of #2777: an unsigned answer resumed a halted passkey team Start without the trust check.
	unsigned, prepares := operations, 0
	unsigned.prepare = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		prepares++
		return operations.prepare(ctx, request)
	}
	refused := submitTeamCreate(t.Context(), fixture.store, fixture.env, fixture.state, query, unsigned, func(context.Context) bool { return true })
	unchanged, _, err := fixture.store.LookupOwnerAction(query)
	if fixture.applyCall != 0 || prepares != 0 || !strings.Contains(refused.Reason, "amq team new --action-id "+query.ActionID) ||
		err != nil || !reflect.DeepEqual(unchanged, saved) {
		t.Fatalf("unsigned schema-2 resume = %+v, Prepare calls = %d, Apply calls = %d, record changed = %t, err=%v",
			refused, prepares, fixture.applyCall, !reflect.DeepEqual(unchanged, saved), err)
	}
	result = continueTeamCreate(t.Context(), fixture.store, fixture.env, saved, query, plan, operations)
	saved, found, err = fixture.store.LookupOwnerAction(query)
	if err != nil || !found || saved.State != teamComplete || result.ID != "message-one" {
		t.Fatalf("schema-2 saved-action continuation = %+v, saved = %+v, found=%t, err=%v", result, saved, found, err)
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

// Review finding: browser schema-2 creation bypassed terminal trust confirmation.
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
	plan.Fleet, plan.FleetData, err = teamFleetForm(fixture.request, repository, false, false)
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

type teamPlacementCase struct {
	launcher string
	plan     teamCreatePlan
	request  launchapi.PrepareRequestV1
}

// teamPlacementCases builds, with the production builders, one schema-2 plan
// and its launch request for each managed launcher.
func teamPlacementCases(t *testing.T) []teamPlacementCase {
	t.Helper()
	fixture := newTeamCreateTestEnvWithProbe(t, "", false)
	launchers := []string{internallaunch.LauncherTMux, internallaunch.LauncherGhostty, internallaunch.LauncherCMux, internallaunch.LauncherRex}
	repository := board.TeamRepository{Name: "demo", ProjectRoot: fixture.project, Base: "HEAD", Harness: "claude",
		Models: map[string]string{"opus": "claude-opus-5-5"}, LauncherPreference: append(launchers, internallaunch.LauncherCommands)}
	cases := make([]teamPlacementCase, 0, len(launchers))
	for _, launcher := range launchers {
		request := board.TeamCreateRequest{SchemaVersion: 2, Name: "alpha", Repository: "demo", Mission: "Read.", Launcher: launcher,
			Seats: []board.TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}, {Type: "coder", Harness: "claude", Model: "claude-opus-5-5"}}}
		plan, err := makeTeamCreatePlan(request, repository, fixture.store, fixture.env.Now())
		if err != nil {
			t.Fatalf("%s plan: %v", launcher, err)
		}
		plan.Launcher = launcher // teamSetupPreflight fills it in production
		prepare, err := teamPrepareRequest(plan, fixture.store, fixture.env)
		if err != nil {
			t.Fatalf("%s request: %v", launcher, err)
		}
		cases = append(cases, teamPlacementCase{launcher: launcher, plan: plan, request: prepare})
	}
	return cases
}

// teamPlacementWant is where each managed launcher places a new team.
var teamPlacementWant = map[string]internallaunch.Placement{
	internallaunch.LauncherTMux:    {Target: internallaunch.PlacementTargetSession, Layout: internallaunch.PlacementLayoutMain},
	internallaunch.LauncherGhostty: {Target: internallaunch.PlacementTargetNewWindow, Layout: internallaunch.PlacementLayoutMain},
	internallaunch.LauncherCMux:    {Target: internallaunch.PlacementTargetCurrentWindow, Layout: internallaunch.PlacementLayoutColumns},
	internallaunch.LauncherRex:     {Target: internallaunch.PlacementTargetNewWindow, Layout: internallaunch.PlacementLayoutMain},
}

func TestTeamPrepareRequestPlacesLikeTheTeamDeclaration(t *testing.T) {
	// The create request pinned target "session" while the team declaration
	// leaves the target to the launcher, so team creation and a later
	// amq launch of the same team asked for different placements.
	for _, c := range teamPlacementCases(t) {
		fleet, _, err := teamFleet(c.plan.Request, c.plan.Repository)
		if err != nil {
			t.Fatalf("%s fleet: %v", c.launcher, err)
		}
		placement := c.request.Placement
		if placement == nil || string(placement.Target) != fleet.Layout.Target || placement.Layout != launchapi.PlacementMain || fleet.Layout.Type != internallaunch.LayoutMain {
			t.Errorf("%s: request placement %+v, declaration layout %+v; want the declaration target with layout main", c.launcher, placement, fleet.Layout)
		}
	}
}

func TestTeamPreparePreviewPlacesOnEveryManagedLauncher(t *testing.T) {
	// Team creation asked every launcher for a tmux session, so
	// `amq team new --launcher ghostty` (and cmux and rex) stopped at the
	// preview with placement_unsupported.
	//
	// The real launch Prepare resolves the team placement for each managed
	// launcher. Each launcher program is a fake that starts nothing, so no
	// terminal or Ghostty window can open; Prepare still resolves the
	// placement, and only the placement is checked.
	fakeBin := t.TempDir()
	scripts := map[string]string{
		"claude":    "#!/bin/sh\necho '2.1.233 (Claude Code)'\n",
		"tmux":      "#!/bin/sh\nif [ \"$1\" = -V ]; then echo 'tmux 3.5a'; exit 0; fi\nexit 1\n",
		"osascript": "#!/bin/sh\nexit 1\n",
		"cmux":      "#!/bin/sh\nexit 1\n",
		"rex":       "#!/bin/sh\nexit 1\n",
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Only the fakes are on PATH, so a real osascript, cmux or rex never runs.
	t.Setenv("PATH", fakeBin)
	for _, name := range []string{"CMUX_BUNDLED_CLI_PATH", "REX_BIN_DIR", "TMUX"} {
		t.Setenv(name, "")
	}
	for _, c := range teamPlacementCases(t) {
		prepared, err := launchapi.Prepare(t.Context(), c.request)
		if err != nil {
			t.Fatalf("%s prepare: %v", c.launcher, err)
		}
		got, want := prepared.Preview.Placement, teamPlacementWant[c.launcher]
		if got == nil || !got.Supported || string(got.Effective.Target) != want.Target || string(got.Effective.Layout) != want.Layout {
			t.Errorf("%s: prepared placement %+v (outcome %q, reason %q), want supported %s/%s", c.launcher, got, prepared.Outcome, prepared.Reason, want.Target, want.Layout)
		}
	}
}
