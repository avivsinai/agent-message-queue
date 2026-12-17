package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

// These tests use real AMQ CLI operations. Only typed launch and the named
// interruption at the owner-delivery command boundary are replaced.
func realTeamRecoveryFixture(t *testing.T) (teamRealCLIFixture, board.AnswerRequest, board.TeamCreateRequest, teamCreateOperations) {
	t.Helper()
	f := newTeamRealCLIFixture(t)
	if err := f.store.Commit(t.Context(), board.Acquisition{ProjectID: f.state.ProjectID, Input: f.state.Input}); err != nil {
		t.Fatal(err)
	}
	var err error
	f.state, err = f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	request := board.TeamCreateRequest{
		SchemaVersion: 1,
		Name:          "recovery-team",
		Repository:    "example",
		Mission:       "    preserve indentation\nKeep $HOME, \"double quotes\", 'single quotes', and `backticks` literal.\n",
		Coders:        []board.TeamCreateCoder{{Model: "standard"}},
	}
	payload := mustTeamProofJSON(t, request)
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: fmt.Sprintf("A-%08x-%012x", time.Now().Unix()/60, 1), Payload: string(payload)}
	operations := newTeamTestOperations(t, f.base, false, new(int))
	return f, q, request, operations
}

func TestTeamCreateLegacyRefusalUndoRemovesSavedFleet(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	operations.afterSessionCreate = func() { panic("stop after session create") }
	if _, panicked := callTeamCreate(t, f, q, operations); panicked == nil {
		t.Fatal("first call did not stop")
	}
	saved, found, err := f.store.LookupOwnerAction(q)
	if err != nil || !found {
		t.Fatalf("lookup saved session: %v, %t", err, found)
	}
	plan, err := decodeTeamCreatePlan(saved.Payload, request, f.store)
	if err != nil {
		t.Fatal(err)
	}
	if plan.SessionRootID, err = fsq.StableTreeIdentity(plan.SessionRoot); err != nil {
		t.Fatal(err)
	}
	fleet, data, err := legacyTeamFleet(request, plan.Repository)
	if err != nil {
		t.Fatal(err)
	}
	plan.Fleet, plan.FleetData, plan.LegacyRecovery = fleet, data, true
	if err := os.WriteFile(plan.FleetPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.CommitOwnerAction(q, saved.State, teamSessionCreated, saved.Result, payload, false); err != nil {
		t.Fatal(err)
	}
	resume := newTeamTestOperationsForRecovery(t, f.base, false, new(int), false)
	resume.apply = func(_ context.Context, request launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		return launchapi.ApplyResultV1{ResultVersion: launchapi.ResultVersionV1, SubjectSchema: launchapi.SubjectSchemaV2,
			SubjectDigest: request.SubjectDigest, Backend: "tmux", Outcome: "refused", Disposition: launchapi.MutationDispositionNotAppliedV1}, nil
	}
	result, panicked := callTeamCreate(t, f, q, resume)
	if panicked != nil || result.Outcome != "launch undone" || result.Indeterminate {
		t.Fatalf("legacy undo = %+v, panic=%v", result, panicked)
	}
	if _, err := os.Stat(plan.FleetPath); !os.IsNotExist(err) {
		t.Fatalf("saved fleet remains after undo: %v", err)
	}
	after, found, err := f.store.LookupOwnerAction(q)
	if err != nil || !found || after.State != teamRefused || !after.Terminal {
		t.Fatalf("legacy undo state = %+v, %t, %v", after, found, err)
	}
}

func TestTeamCreateRetriesDeliveryAfterCommittedLaunch(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	calls := 0
	operations.beforeMission = func() {
		calls++
		panic("injected interruption before Mission delivery")
	}
	func() {
		defer func() {
			if got := recover(); got != "injected interruption before Mission delivery" {
				t.Fatalf("interruption = %v", got)
			}
		}()
		_ = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	}()
	if calls != 1 {
		t.Fatalf("pre-Mission delivery calls = %d", calls)
	}
	saved, found, err := f.store.LookupOwnerAction(q)
	if err != nil || !found || saved.State != teamApplied || saved.Terminal {
		t.Fatalf("saved launch stage = %+v, found=%t, error=%v", saved, found, err)
	}

	calls = 0
	operations.beforeMission = nil
	operations.exec = func(ctx context.Context, env board.Env, dir string, argv []string, stdin io.Reader) ([]byte, error) {
		calls++
		return execPinnedOwnerAMQ(ctx, env, dir, argv, stdin)
	}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if result.ID == "" || result.Recipient != request.Name+"-lead" || result.Indeterminate || calls != 1 {
		t.Fatalf("resumed Mission = %+v, prior calls=%d", result, calls)
	}
	replayed := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if !replayed.Replayed || replayed.ID != result.ID || calls != 1 {
		t.Fatalf("completed replay = %+v, calls=%d", replayed, calls)
	}
	mission, err := f.env.Run.Run(t.Context(), f.base, []string{"amq", "read", "--root", filepath.Join(f.base, request.Name), "--me", request.Name + "-lead", "--id", result.ID, "--json"})
	requireRealMissionBody(t, mission, request.Mission, err)
}

func TestTeamCreateUnknownSendResultNeverResends(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	calls := 0
	messageID := ""
	operations.exec = func(ctx context.Context, env board.Env, dir string, argv []string, stdin io.Reader) ([]byte, error) {
		calls++
		raw, err := execPinnedOwnerAMQ(ctx, env, dir, argv, stdin)
		if err != nil {
			return nil, err
		}
		var sent struct{ ID string }
		if err := json.Unmarshal(raw, &sent); err != nil || sent.ID == "" {
			t.Fatalf("real CLI send returned %s, error=%v", raw, err)
		}
		messageID = sent.ID
		return nil, errors.New("injected lost response after the real send committed")
	}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if !result.Indeterminate || calls != 1 || messageID == "" {
		t.Fatalf("unknown Mission result = %+v, calls=%d, id=%q", result, calls, messageID)
	}
	if !bytes.Contains([]byte(result.CheckThread), []byte("--session "+request.Name)) || bytes.Contains([]byte(result.CheckThread), []byte(f.base)) {
		t.Fatalf("Mission inspection is not session-routed: %s", result.CheckThread)
	}
	saved, found, err := f.store.LookupOwnerAction(q)
	if err != nil || !found || saved.State != teamMissionSending || saved.Terminal {
		t.Fatalf("saved uncertain Mission = %+v, found=%t, error=%v", saved, found, err)
	}

	retry := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if !retry.Indeterminate || calls != 1 {
		t.Fatalf("uncertain Mission retry = %+v, delivery calls=%d", retry, calls)
	}
	mission, err := f.env.Run.Run(t.Context(), f.base, []string{"amq", "read", "--root", filepath.Join(f.base, request.Name), "--me", request.Name + "-lead", "--id", messageID, "--json"})
	requireRealMissionBody(t, mission, request.Mission, err)
}

func requireRealMissionBody(t *testing.T, raw []byte, mission string, readErr error) {
	t.Helper()
	var message struct{ Body string }
	if readErr != nil || json.Unmarshal(raw, &message) != nil || !strings.HasPrefix(message.Body, mission+"\n\n") {
		t.Fatalf("Mission body did not preserve the original bytes: %s, error=%v", raw, readErr)
	}
}
