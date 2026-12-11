package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func TestOwnerDispatchActionsWithFakeRunner(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	versionOK := func(context.Context) bool { return true }
	spec := ownerDispatchSpec()

	t.Run("assign happy path and replay", func(t *testing.T) {
		var calls int
		var gotArgv []string
		var gotStdin string
		fakeExec := func(_ context.Context, _ board.Env, _ string, argv []string, stdin io.Reader) ([]byte, error) {
			calls++
			gotArgv = slices.Clone(argv)
			if stdin != nil {
				b, _ := io.ReadAll(stdin)
				gotStdin = string(b)
			}
			return json.Marshal(dispatchCommandResult{
				Item:         "proj-1",
				Thread:       board.DispatchThreadID("proj-1"),
				Tracker:      "beads",
				Opener:       "msg-open-1",
				BusCommitted: true,
				Assignee:     "worker",
			})
		}
		q := board.AnswerRequest{
			Action:   board.ActionDispatchAssign,
			ActionID: ownerSendTestID("A-111111111111"),
			Item:     "proj-1",
			Handle:   "worker",
			Text:     "Ship the feature.",
		}
		res := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, spec, fakeExec, versionOK)
		if !res.OK || res.Assignee != "worker" || res.ID != "msg-open-1" || res.Replayed {
			t.Fatalf("assign result = %+v", res)
		}
		wantArgv := []string{"amq", "dispatch", "assign", "proj-1", "--me", "user", "--to", "worker", "--body", "-", "--json"}
		if !slices.Equal(gotArgv, wantArgv) || gotStdin != "Ship the feature." {
			t.Fatalf("argv=%q stdin=%q", gotArgv, gotStdin)
		}
		replay := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, spec, fakeExec, versionOK)
		if !replay.OK || !replay.Replayed || replay.ID != "msg-open-1" || calls != 1 {
			t.Fatalf("replay = %+v calls=%d", replay, calls)
		}
		q.Action = board.ActionDispatchReopen
		q.ActionID = ownerSendTestID("A-aaaaaaaaaaaa")
		reopened := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, spec, fakeExec, versionOK)
		if !reopened.OK || !slices.Contains(gotArgv, "--reopen") {
			t.Fatalf("reopen = %+v, argv=%q", reopened, gotArgv)
		}
	})

	t.Run("move happy path", func(t *testing.T) {
		var gotArgv []string
		fakeExec := func(_ context.Context, _ board.Env, _ string, argv []string, _ io.Reader) ([]byte, error) {
			gotArgv = slices.Clone(argv)
			return json.Marshal(dispatchCommandResult{
				Item:         "proj-2",
				Thread:       board.DispatchThreadID("proj-2"),
				Tracker:      "beads",
				Opener:       "msg-open-2",
				Settlement:   "msg-settle-2",
				Notice:       "msg-notice-2",
				BusCommitted: true,
				Assignee:     "asker",
			})
		}
		q := board.AnswerRequest{
			Action:   board.ActionDispatchMove,
			Expect:   "prior-opener",
			ActionID: ownerSendTestID("A-222222222222"),
			Item:     "proj-2",
			Handle:   "asker",
			Reason:   "rebalancing queue",
		}
		res := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, spec, fakeExec, versionOK)
		if !res.OK || res.Assignee != "asker" || res.ID != "msg-open-2" {
			t.Fatalf("move result = %+v", res)
		}
		wantArgv := []string{"amq", "dispatch", "move", "proj-2", "--me", "user", "--to", "asker", "--reason", "rebalancing queue", "--expect", "prior-opener", "--json"}
		if !slices.Equal(gotArgv, wantArgv) {
			t.Fatalf("argv=%q want=%q", gotArgv, wantArgv)
		}
	})

	t.Run("finish happy path", func(t *testing.T) {
		var gotArgv []string
		fakeExec := func(_ context.Context, _ board.Env, _ string, argv []string, _ io.Reader) ([]byte, error) {
			gotArgv = slices.Clone(argv)
			return json.Marshal(dispatchCommandResult{
				Item:         "proj-3",
				Thread:       board.DispatchThreadID("proj-3"),
				Tracker:      "beads",
				Opener:       "msg-open-3",
				Settlement:   "msg-settle-3",
				BusClosed:    true,
				BusCommitted: true,
				Assignee:     "worker",
			})
		}
		q := board.AnswerRequest{
			Action:   board.ActionDispatchFinish,
			Expect:   "current-opener",
			ActionID: ownerSendTestID("A-333333333333"),
			Item:     "proj-3",
			PR:       "2070",
		}
		res := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, spec, fakeExec, versionOK)
		if !res.OK || !res.BusClosed || res.ID != "msg-settle-3" {
			t.Fatalf("finish result = %+v", res)
		}
		wantArgv := []string{"amq", "dispatch", "finish", "proj-3", "--me", "user", "--expect", "current-opener", "--pr", "2070", "--json"}
		if !slices.Equal(gotArgv, wantArgv) {
			t.Fatalf("argv=%q want=%q", gotArgv, wantArgv)
		}
	})

	t.Run("refused finish reports verbatim refusal", func(t *testing.T) {
		const refusal = "finish requires a verified merged PR and merge commit"
		fakeExec := func(_ context.Context, _ board.Env, _ string, _ []string, _ io.Reader) ([]byte, error) {
			raw, _ := json.Marshal(dispatchCommandResult{
				Item:   "proj-4",
				Thread: board.DispatchThreadID("proj-4"),
				Error:  refusal,
			})
			return raw, exitcode.WithExitCode(exitGeneral, errors.New("amq: "+refusal))
		}
		q := board.AnswerRequest{
			Action:   board.ActionDispatchFinish,
			Expect:   "current-opener",
			ActionID: ownerSendTestID("A-444444444444"),
			Item:     "proj-4",
		}
		res := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, spec, fakeExec, versionOK)
		if res.OK || res.Indeterminate || res.Reason != refusal {
			t.Fatalf("refused finish result = %+v, want verbatim refusal %q", res, refusal)
		}
		// Exact retry replays the saved terminal refusal without re-executing.
		replay := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, spec, func(context.Context, board.Env, string, []string, io.Reader) ([]byte, error) {
			t.Fatal("refused action re-executed on replay")
			return nil, nil
		}, versionOK)
		if replay.OK || !replay.Replayed || replay.Reason != refusal {
			t.Fatalf("refusal replay = %+v", replay)
		}
	})

	t.Run("partial commit stays indeterminate", func(t *testing.T) {
		fakeExec := func(_ context.Context, _ board.Env, _ string, _ []string, _ io.Reader) ([]byte, error) {
			raw, _ := json.Marshal(dispatchCommandResult{
				Item:         "proj-5",
				Thread:       board.DispatchThreadID("proj-5"),
				Opener:       "msg-open-5",
				BusCommitted: true,
				FailedLeg:    "tracker",
				Error:        "bd update failed",
			})
			return raw, errors.New("amq: bd update failed")
		}
		q := board.AnswerRequest{
			Action:   board.ActionDispatchAssign,
			ActionID: ownerSendTestID("A-555555555555"),
			Item:     "proj-5",
			Handle:   "worker",
			Text:     "Brief",
		}
		res := runOwnerActionWithExec(t.Context(), f.store, f.env, state, q, spec, fakeExec, versionOK)
		if res.OK || !res.Indeterminate || res.CheckThread == "" || res.Reason != "bd update failed" {
			t.Fatalf("partial commit result = %+v", res)
		}
	})
}

func TestOwnerDispatchLiveAssignAndRefusedFinish(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	assignID := ownerSendTestID("A-666666666666")
	assignBody := `{"action":"dispatch.assign","action_id":"` + assignID + `","item":"proj-live-1","handle":"worker","text":"Build the dispatch runner."}`
	w := f.serve(f.request(assignBody))
	var assigned board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &assigned); err != nil || w.Code != http.StatusOK || !assigned.OK || assigned.Assignee != "worker" || assigned.ID == "" {
		t.Fatalf("assign HTTP %d result %+v err %v body %s", w.Code, assigned, err, w.Body.String())
	}

	// Verify the seat actually received the dispatched todo request in its mailbox.
	raw := f.run("list", "--root", f.store.BaseRoot, "--me", "worker", "--json")
	if !strings.Contains(string(raw), assigned.ID) || !strings.Contains(string(raw), "proj-live-1") {
		t.Fatalf("worker inbox missing dispatched request %s: %s", assigned.ID, raw)
	}

	// Refused finish on an unassigned item returns HTTP 409 with verbatim dispatch refusal.
	unassignedFinish := `{"action":"dispatch.finish","action_id":"` + ownerSendTestID("A-888888888888") + `","item":"proj-missing","expect":"` + assigned.ID + `"}`
	w = f.serve(f.request(unassignedFinish))
	var refused board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &refused); err != nil || w.Code != http.StatusConflict || refused.OK || !strings.Contains(refused.Reason, "no retained assignment for proj-missing") {
		t.Fatalf("refused finish HTTP %d result %+v err %v body %s", w.Code, refused, err, w.Body.String())
	}

	// Finish the live assignment with a disposition + reason and verify bus settlement.
	finishID := ownerSendTestID("A-777777777777")
	finishBody := `{"action":"dispatch.finish","action_id":"` + finishID + `","item":"proj-live-1","expect":"` + assigned.ID + `","disposition":"wontfix","reason":"superseded by another bead"}`
	w = f.serve(f.request(finishBody))
	var finished board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &finished); err != nil || w.Code != http.StatusOK || !finished.OK || !finished.BusClosed {
		t.Fatalf("finish HTTP %d result %+v err %v body %s", w.Code, finished, err, w.Body.String())
	}
}

func TestAllowlistedOwnerArgv(t *testing.T) {
	t.Parallel()
	for _, good := range [][]string{
		{"amq", "send", "--me", "user", "--to", "worker", "--kind", "todo", "--body", "-", "--json"},
		{"amq", "dispatch", "assign", "proj-1", "--me", "user", "--to", "worker", "--json"},
		{"amq", "dispatch", "move", "proj-1", "--me", "user", "--to", "worker", "--reason", "handoff", "--json"},
		{"amq", "dispatch", "finish", "proj-1", "--me", "user", "--pr", "10", "--json"},
	} {
		if !allowlistedOwnerArgv(good) {
			t.Errorf("allowlistedOwnerArgv(%q) = false, want true", good)
		}
	}
	for _, bad := range [][]string{
		{"sh", "-c", "amq dispatch assign proj-1 --me user"},
		{"amq", "dispatch", "land", "proj-1", "--me", "user", "--pr", "10"},
		{"amq", "dispatch", "assign", "proj-1", "--me", "worker", "--to", "asker"},
		{"amq", "dispatch", "assign", "--help", "--me", "user"},
		{"amq", "doctor", "--me", "user"},
	} {
		if allowlistedOwnerArgv(bad) {
			t.Errorf("allowlistedOwnerArgv(%q) = true, want false", bad)
		}
	}
}
