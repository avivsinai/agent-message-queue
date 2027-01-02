package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestTeamCreateReplayRefusesNonOwnerBeforeApply(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	operations := newTeamTestOperations(t, f.base, true, &f.applyCall)
	prepared := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, operations, func(context.Context) bool { return true })
	if len(prepared.Choices) != 1 || f.applyCall != 0 {
		t.Fatalf("prepare = %+v, applies=%d", prepared, f.applyCall)
	}
	answer := f.answer
	answer.Item = prepared.Choices[0].ActionID
	answer.Option = string(launchapi.DecisionAcceptDegraded)
	runner := f.env.Run.(execRunner)
	runner.initialActor, runner.actorCaptured = "coder", true
	f.env.Run = runner
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, answer, operations, func(context.Context) bool { return true })
	if result.Reason != ownerAnswerNotice(f.env) || result.Indeterminate || f.applyCall != 0 {
		t.Fatalf("non-owner replay = %+v, applies=%d", result, f.applyCall)
	}
	saved, found, err := f.store.LookupOwnerAction(answer)
	if err != nil || !found || saved.State != teamLaunchPrepared {
		t.Fatalf("saved launch = %+v, found=%t, error=%v", saved, found, err)
	}
	if _, err := os.Stat(teamTestEvidence("mission")); !os.IsNotExist(err) {
		t.Fatalf("non-owner replay sent Mission: %v", err)
	}
}

func TestTeamCreatePreflightLogsSanitizedCause(t *testing.T) {
	f, q, _, operations := realTeamRecoveryFixture(t)
	runner := f.env.Run.(execRunner)
	realAMQ := runner.amqExe
	fakeAMQ := filepath.Join(t.TempDir(), "fake-amq")
	script := "#!/bin/sh\nif [ \"$1\" = setup ]; then printf '%s\\n' \"$AMQ_TEST_TEAM_SETUP_ERROR\" >&2; exit 1; fi\nexec " + shellTestQuote(realAMQ) + " \"$@\"\n"
	if err := os.WriteFile(fakeAMQ, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	runner.amqExe = fakeAMQ
	baseEnv := append([]string(nil), runner.amqEnv...)
	for _, line := range []string{
		"amq: open /home/John Smith/acme-repo/.amqrc: permission denied",
		`stat C:\Users\John Smith\acme-repo\.amqrc: The system cannot find the path specified.`,
		`fork/exec C:\Users\John Smith\acme-repo\amq.exe: The system cannot find the file specified.`,
		`open \\server\share\John Smith\acme-repo\.amqrc: Access is denied.`,
	} {
		t.Run(line, func(t *testing.T) {
			runner.amqEnv = append(append([]string(nil), baseEnv...), "AMQ_TEST_TEAM_SETUP_ERROR="+line)
			f.env.Run = runner
			// amq team new logs LogStep and LogCause; the reply shows Reason.
			result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
			for _, private := range []string{"Smith", "acme-repo", f.base, realAMQ} {
				if strings.Contains(result.Reason, private) || strings.Contains(result.LogCause, private) {
					t.Fatalf("preflight exposed a path part %q: reason=%q cause=%q", private, result.Reason, result.LogCause)
				}
			}
			if result.OK || result.ID != "" || !strings.Contains(result.Reason, "team setup preflight failed") {
				t.Fatalf("preflight result = %+v", result)
			}
			if result.ActionID != q.ActionID || result.Session != "recovery-team" || result.LogStep != "setup-preview" || !strings.Contains(result.LogCause, "<path>") {
				t.Fatalf("preflight diagnostic = %+v", result)
			}
			if _, found, err := f.store.LookupOwnerAction(q); err != nil || found {
				t.Fatalf("failed preflight reserved an action: found=%t, error=%v", found, err)
			}
		})
	}
}

func TestTeamCreateLogCauseScrubsQuotedPathsWithSpaces(t *testing.T) {
	for _, path := range []string{"/home/John Smith/acme-repo/.amqrc", `C:\Users\John Smith\acme-repo\.amqrc`} {
		cause := fmt.Errorf("setup refused '%s'", path)
		got := teamCreateLogCause(cause, "")
		if strings.Contains(got, "John Smith") || strings.Contains(got, "acme-repo") || !strings.Contains(got, "<path>") {
			t.Fatalf("log cause retained a path with spaces: %q", got)
		}
	}
}

func TestTeamCreateSavesApplyingStatesBeforeMutations(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	operations := newTeamTestOperations(t, f.base, false, &f.applyCall)
	setupSaved, launchSaved := false, false
	operations.beforeSetupApply = func() {
		saved, found, err := f.store.LookupOwnerAction(f.answer)
		if err != nil || !found {
			t.Fatalf("setup action was not saved: found=%t, error=%v", found, err)
		}
		setupSaved = saved.State == teamSetupApplying
		plan, decodeErr := decodeTeamCreatePlan(saved.Payload, f.request, f.store)
		if decodeErr != nil || len(plan.DeclarationFiles) != len(teamDeclarationPaths) {
			t.Fatalf("setup applying rollback record = %+v, error=%v", plan.DeclarationFiles, decodeErr)
		}
	}
	realApply := operations.apply
	operations.apply = func(ctx context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		saved, found, err := f.store.LookupOwnerAction(f.answer)
		if err != nil || !found {
			t.Fatalf("launch action was not saved: found=%t, error=%v", found, err)
		}
		launchSaved = saved.State == teamLaunchApplying
		return realApply(ctx, request)
	}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, operations, func(context.Context) bool { return true })
	if result.Indeterminate || result.ID == "" || !setupSaved || !launchSaved {
		t.Fatalf("mutation states: setup=%t launch=%t result=%+v", setupSaved, launchSaved, result)
	}
}

func TestTeamCreateValidatesRecordHubBeforeReservation(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	t.Setenv("AM_BASE_ROOT", "")
	other := filepath.Join(f.project, "hub-without-default-name")
	if err := fsq.EnsureRootDirs(other); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(other, "meta", "config.json"), config.Config{Version: 1, CreatedUTC: "2026-01-01T00:00:00Z", Agents: []string{"user"}}, false); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(other)
	if err != nil {
		t.Fatal(err)
	}
	f.store.BaseRoot, f.store.BaseRootID = other, identity
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, newTeamTestOperations(t, f.base, false, &f.applyCall), func(context.Context) bool { return true })
	if result.Reason != "the Team-record hub is unavailable" || result.Indeterminate {
		t.Fatalf("unknown hub result = %+v", result)
	}
	if _, found, err := f.store.LookupOwnerAction(f.answer); err != nil || found {
		t.Fatalf("unknown hub reserved an action: found=%t, error=%v", found, err)
	}
	if _, err := os.Stat(filepath.Join(other, f.request.Name)); !os.IsNotExist(err) {
		t.Fatalf("unknown hub created a session: %v", err)
	}
}

func TestTeamCreateInFlightMutationDoesNotApplyAgain(t *testing.T) {
	for _, state := range []string{teamSessionCreating, teamSetupApplying, teamLaunchApplying, teamMissionSending} {
		t.Run(state, func(t *testing.T) {
			f := newTeamCreateTestEnvWithMode(t, "")
			record := board.OwnerActionRecord{State: state}
			result := continueTeamCreate(t.Context(), f.store, f.env, record, f.answer, f.plan, newTeamTestOperations(t, f.base, false, &f.applyCall))
			if !result.Indeterminate || result.LogStep != state || f.applyCall != 0 {
				t.Fatalf("in-flight retry = %+v, applies=%d", result, f.applyCall)
			}
			if hasThread := result.CheckThread != ""; hasThread != (state == teamMissionSending) {
				t.Fatalf("in-flight check_thread = %q for %s", result.CheckThread, state)
			}
			if namesWay := strings.Contains(result.Reason, "the same amq team new command") && strings.Contains(result.Reason, board.Quote([]string{"amq", "session", "remove", "--root", f.base, f.plan.Request.Name})); namesWay != (state != teamMissionSending) {
				t.Fatalf("in-flight reason = %q for %s", result.Reason, state)
			}
		})
	}
}

func TestTeamCreateDetectsHubRosterChange(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	path := filepath.Join(f.base, "meta", "config.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(raw, []byte(`"user"`), []byte(`"user","other"`), 1)
	if bytes.Equal(raw, changed) {
		t.Fatal("hub fixture did not change")
	}
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if teamHubUnchanged(f.plan, f.store) {
		t.Fatal("hub roster change was not detected")
	}
}

func teamDeclarationFixture(t *testing.T, project string, fleet internallaunch.ProjectConfig, recoverExited, saveRoles bool) (internallaunch.ProjectConfig, []byte) {
	t.Helper()
	fleet.RecoverExitedSeats = recoverExited
	declared, err := fleet.DeclaredAgents()
	if err != nil {
		t.Fatal(err)
	}
	fleet.Agents = declared
	for i := range fleet.Agents {
		fleet.Agents[i].Adapter = ""
		if !saveRoles {
			fleet.Agents[i].LaunchRole = ""
		}
	}
	data, err := json.MarshalIndent(fleet, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	parsed, err := internallaunch.ParseProjectConfig(filepath.Join(project, ".amq", "launch.json"), data)
	if err != nil {
		t.Fatal(err)
	}
	return parsed, data
}

func assertTeamCreateAdoptsDeclaration(t *testing.T, f teamCreateTestEnv, request board.TeamCreateRequest, repository board.TeamRepository, released []byte, recoverExited bool) {
	t.Helper()
	path := filepath.Join(f.project, ".amq", "launch.json")
	if err := os.WriteFile(path, released, 0o600); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	answer := f.answer
	answer.Payload = string(payload)
	ops := newTeamTestOperationsForRecovery(t, f.base, true, &f.applyCall, recoverExited)
	ops.confirmedTrust = true
	first := submitTeamCreate(t.Context(), f.store, f.env, f.state, answer, ops, func(context.Context) bool { return true })
	if first.Indeterminate || len(first.Choices) != 1 {
		t.Fatalf("same-name start = %+v", first)
	}
	saved, found, err := f.store.LookupOwnerAction(answer)
	if err != nil || !found {
		t.Fatalf("same-name action lookup: found=%t err=%v", found, err)
	}
	plan, err := decodeTeamCreatePlan(saved.Payload, request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plan.FleetData, released) {
		t.Fatalf("same-name plan re-encoded declaration:\n%s\nwant:\n%s", plan.FleetData, released)
	}
	answer.Item, answer.Option = first.Choices[0].ActionID, string(launchapi.DecisionAcceptDegraded)
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, answer, ops, func(context.Context) bool { return true })
	if result.Indeterminate || result.ID != "message-one" || f.applyCall != 1 {
		t.Fatalf("same-name resume = %+v, applies=%d", result, f.applyCall)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, released) {
		t.Fatalf("existing declaration changed: %v", err)
	}
}

// #2699 ruling (https://github.com/avivsinai/agent-message-queue/pull/2699#issuecomment-7821311446):
// a team over an existing same-name declaration without the key keeps
// recovery off, and its launch choice resumes.
func TestTeamCreateAdoptsSameNameReleasedDeclaration(t *testing.T) {
	for _, test := range []struct {
		name          string
		recoverExited bool
		saveRoles     bool
	}{
		// Review finding: the released declaration without recovery or roles was refused.
		{name: "before recovery"},
		// Review finding: the v0.350.0 declaration with recovery but no roles was refused.
		{name: "recovery without roles", recoverExited: true},
		// Review finding: a role-bearing declaration without recovery was upgraded to recovery on.
		{name: "roles without recovery", saveRoles: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newTeamCreateTestEnvWithMode(t, "")
			_, released := teamDeclarationFixture(t, f.project, f.plan.Fleet, test.recoverExited, test.saveRoles)
			assertTeamCreateAdoptsDeclaration(t, f, f.request, f.plan.Repository, released, test.recoverExited)
		})
	}
}

// Review finding: a team over a same-name declaration replaced a role that a
// person had set there, and the preview did not name the change.
func TestTeamCreateRefusesSameNameDeclarationWithOtherRole(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	_, released := teamDeclarationFixture(t, f.project, f.plan.Fleet, true, true)
	edited := bytes.Replace(released, []byte(`"launch_role": "lead"`), []byte(`"launch_role": "reviewer"`), 1)
	if bytes.Equal(edited, released) {
		t.Fatal("fixture has no lead role")
	}
	if err := os.WriteFile(filepath.Join(f.project, ".amq", "launch.json"), edited, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := makeTeamCreatePlan(f.request, f.plan.Repository, f.store, f.env.Now()); err == nil || !strings.Contains(err.Error(), "differs from the requested team") {
		t.Fatalf("plan over another saved role = %v, want a refusal", err)
	}
}

func TestTeamCreateAdoptsSameNameSchema2ConsultantDeclaration(t *testing.T) {
	for _, recoverExited := range []bool{false, true} {
		// Review finding: derived consultant roles hid the released no-role encoding.
		t.Run(fmt.Sprintf("recovery_%t", recoverExited), func(t *testing.T) {
			f := newTeamCreateTestEnvWithMode(t, "")
			request := consultantWriterRequest()
			repository := consultantWriterRepository(f.project)
			fleet, _, err := teamFleet(request, repository)
			if err != nil {
				t.Fatal(err)
			}
			_, released := teamDeclarationFixture(t, f.project, fleet, recoverExited, false)
			path := filepath.Join(f.project, ".amq", "launch.json")
			if err := os.WriteFile(path, released, 0o600); err != nil {
				t.Fatal(err)
			}
			plan, err := makeTeamCreatePlan(request, repository, f.store, f.env.Now())
			if err != nil {
				t.Fatal(err)
			}
			if plan.Fleet.RecoverExitedSeats != recoverExited || !bytes.Equal(plan.FleetData, released) {
				t.Fatalf("schema-2 adoption re-encoded declaration:\n%s\nwant:\n%s", plan.FleetData, released)
			}
		})
	}
}

// Review finding: resume rejected a v0.350.0 saved action with recovery and no roles.
func TestDecodeTeamCreatePlanV0350SavedAction(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	plan := f.plan
	plan.Fleet, plan.FleetData = teamDeclarationFixture(t, f.project, plan.Fleet, true, false)
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := decodeTeamCreatePlan(raw, f.request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	if !resumed.Fleet.RecoverExitedSeats || !bytes.Equal(resumed.FleetData, plan.FleetData) {
		t.Fatalf("v0.350.0 resume changed declaration: %+v", resumed.Fleet)
	}
	for _, agent := range resumed.Fleet.Agents {
		if agent.LaunchRole != "" {
			t.Fatalf("v0.350.0 resume added role %q", agent.LaunchRole)
		}
	}
}

func TestDecodeTeamCreatePlanV0350Schema2ConsultantSavedAction(t *testing.T) {
	for _, recoverExited := range []bool{false, true} {
		// Review finding: schema-2 consultant saved actions had no no-role resume coverage.
		t.Run(fmt.Sprintf("recovery_%t", recoverExited), func(t *testing.T) {
			f := newTeamCreateTestEnvWithMode(t, "")
			request := consultantWriterRequest()
			plan, err := makeTeamCreatePlan(request, consultantWriterRepository(f.project), f.store, f.env.Now())
			if err != nil {
				t.Fatal(err)
			}
			plan.Fleet, plan.FleetData = teamDeclarationFixture(t, f.project, plan.Fleet, recoverExited, false)
			raw, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			resumed, err := decodeTeamCreatePlan(raw, request, f.store)
			if err != nil {
				t.Fatal(err)
			}
			if resumed.Fleet.RecoverExitedSeats != recoverExited || !bytes.Equal(resumed.FleetData, plan.FleetData) {
				t.Fatalf("schema-2 resume changed declaration: %+v", resumed.Fleet)
			}
			consultants := 0
			for _, agent := range resumed.Fleet.Agents {
				if agent.LaunchRole == "consultant" {
					consultants++
				} else if agent.LaunchRole != "" {
					t.Fatalf("schema-2 resume added role %q", agent.LaunchRole)
				}
			}
			if consultants != 1 {
				t.Fatalf("schema-2 resume consultants = %d, want 1", consultants)
			}
		})
	}
}

func TestTeamCreateRefusesSameNameDeclarationWithDifferentContents(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	declaration := f.plan.Fleet
	declaration.Agents[0].Command[2] = "different-model"
	raw, err := json.MarshalIndent(declaration, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(f.project, ".amq", "launch.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, f.answer, newTeamTestOperations(t, f.base, false, &f.applyCall), func(context.Context) bool { return true })
	if !strings.Contains(result.Reason, "same-name declaration differs") || result.Indeterminate {
		t.Fatalf("same-name declaration result = %+v", result)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, after) {
		t.Fatalf("declaration changed: %v", err)
	}
	if _, found, err := f.store.LookupOwnerAction(f.answer); err != nil || found {
		t.Fatalf("different declaration reserved an action: found=%t, error=%v", found, err)
	}
}

func TestTeamCreateSavedPlanMustMatchOriginalRequest(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	raw, err := json.Marshal(f.plan)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	document["request"].(map[string]any)["name"] = "other"
	raw, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeTeamCreatePlan(raw, f.request, f.store); err == nil {
		t.Fatal("saved plan with a different request was accepted")
	}
}
