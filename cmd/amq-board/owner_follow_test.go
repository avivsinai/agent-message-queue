package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func ownerFollowEndBody(actionID, followID string, stop bool) string {
	payload, _ := json.Marshal(board.OwnerFollowEndPayload{FollowID: followID, Stop: stop})
	body, _ := json.Marshal(map[string]any{"action": board.ActionOwnerFollowEnd, "action_id": actionID, "payload": string(payload)})
	return string(body)
}

func ownerFollowForBoardTest(t *testing.T, f *answerFixture, subject string) (string, string) {
	t.Helper()
	raw := f.run("owner", "follow", "--root", f.rootDir, "--me", "worker", "--subject", subject, "--json")
	var created struct{ ID, Thread string }
	if err := json.Unmarshal(raw, &created); err != nil || created.ID == "" {
		t.Fatalf("create follow: %v %s", err, raw)
	}
	return created.ID, created.Thread
}

func postOwnerFollowEnd(f *answerFixture, body string) (int, board.AnswerResult) {
	w := f.serve(f.request(body))
	var result board.AnswerResult
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	return w.Code, result
}

func TestOwnerFollowEndDeliversGotItAndReplays(t *testing.T) {
	var followID string
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) {
		var followThread string
		followID, followThread = ownerFollowForBoardTest(t, f, "Ship the session fix")
		f.run("send", "--root", f.rootDir, "--me", "worker", "--to", "user", "--kind", "status", "--notify", "passive", "--thread", followThread, "--labels", "done", "--refs", followID, "--body", "Finished and verified", "--json")
		f.useAMQRead = true
	})
	actionID := ownerSendTestID("A-0123456789ab")
	code, first := postOwnerFollowEnd(f, ownerFollowEndBody(actionID, followID, false))
	if code != http.StatusOK || first.ID == "" || first.Recipient != "worker" || first.ActionID != actionID {
		t.Fatalf("Got it: HTTP %d result %+v", code, first)
	}
	code, replay := postOwnerFollowEnd(f, ownerFollowEndBody(actionID, followID, false))
	if code != http.StatusOK || !replay.Replayed || replay.ID != first.ID || replay.Thread != first.Thread {
		t.Fatalf("replay: HTTP %d result %+v", code, replay)
	}
	raw := f.run("owner", "follow", "--root", f.rootDir, "--me", "user", "--json")
	var listed struct{ Follows []thread.Follow }
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Follows) != 1 || listed.Follows[0].State != thread.FollowEnded || listed.Follows[0].End == nil ||
		listed.Follows[0].End.ID != first.ID || len(listed.Follows[0].End.To) != 1 || listed.Follows[0].End.To[0] != "worker" {
		t.Fatalf("ended follow = %+v", listed.Follows)
	}
	followContext := listed.Follows[0].End.Context["follow"].(map[string]any)
	if followContext["end"] != followID || followContext["result"] == "" {
		t.Fatalf("Got it context = %+v", followContext)
	}
}

func TestOwnerFollowStopNeedsNoResultAndRejectsBrowserRouting(t *testing.T) {
	var followID string
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) {
		followID, _ = ownerFollowForBoardTest(t, f, "Stop a pending promise")
		f.useAMQRead = true
	})
	code, result := postOwnerFollowEnd(f, ownerFollowEndBody(ownerSendTestID("A-0123456789ab"), followID, false))
	if code != http.StatusConflict || !strings.Contains(result.Reason, "no proved result") {
		t.Fatalf("Got it without result: HTTP %d result %+v", code, result)
	}
	code, result = postOwnerFollowEnd(f, ownerFollowEndBody(ownerSendTestID("A-0123456789ab"), followID, true))
	if code != http.StatusOK || result.ID == "" || result.Recipient != "worker" {
		t.Fatalf("Stop: HTTP %d result %+v", code, result)
	}
	payload := fmt.Sprintf(`{"follow_id":%q,"stop":true,"session":"other","root":"/other"}`, followID)
	body, _ := json.Marshal(map[string]any{"action": board.ActionOwnerFollowEnd, "action_id": ownerSendTestID("A-0123456789ab"), "payload": payload})
	code, result = postOwnerFollowEnd(f, string(body))
	if code != http.StatusBadRequest || !strings.Contains(result.Reason, "invalid") {
		t.Fatalf("browser routing: HTTP %d result %+v", code, result)
	}
}

func TestOwnerFollowPendingJournalRecoversAndReplays(t *testing.T) {
	var followID string
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) {
		followID, _ = ownerFollowForBoardTest(t, f, "Recover a pending Stop")
		f.useAMQRead = true
	})
	body := ownerFollowEndBody(ownerSendTestID("A-0123456789ab"), followID, true)
	var q board.AnswerRequest
	if err := json.Unmarshal([]byte(body), &q); err != nil {
		t.Fatal(err)
	}
	q.ActionID = ownerSendTestID("A-0123456789ab")
	plan, why := ownerFollowEndPlan(f.store, q, f.model)
	if why != "" {
		t.Fatal(why)
	}
	if _, _, err := f.store.ReserveOwnerAction(q, board.OwnerActionPending); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CommitOwnerAction(q, board.OwnerActionPending, board.OwnerActionPending,
		board.AnswerResult{ActionID: q.ActionID}, ownerFollowEndJournalPayload(q, plan), false); err != nil {
		t.Fatal(err)
	}
	code, recovered := postOwnerFollowEnd(f, body)
	if code != http.StatusOK || recovered.ID == "" || recovered.Indeterminate {
		t.Fatalf("pending recovery: HTTP %d result %+v", code, recovered)
	}
	code, replay := postOwnerFollowEnd(f, body)
	if code != http.StatusOK || !replay.Replayed || replay.ID != recovered.ID {
		t.Fatalf("recovered replay: HTTP %d result %+v", code, replay)
	}
}

func TestOwnerFollowEndedResponseMustMatchPlan(t *testing.T) {
	ended := func(recordID string, context map[string]any) []byte {
		raw, err := json.Marshal(thread.Follow{
			Record: thread.Entry{ID: recordID, Thread: "follow/follow-1"},
			State:  thread.FollowEnded,
			End:    &thread.Entry{ID: "end-1", From: "user", To: []string{"worker"}, Context: map[string]any{"follow": context}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, test := range []struct {
		name, recordID, result string
		stop, commit           bool
	}{
		{name: "Got it exact", recordID: "follow-1", result: "result-1", commit: true},
		{name: "Got it wrong result", recordID: "follow-1", result: "result-2"},
		{name: "Got it wrong record", recordID: "follow-2", result: "result-1"},
		{name: "Stop exact", recordID: "follow-1", stop: true, commit: true},
		{name: "Stop with result", recordID: "follow-1", result: "result-1", stop: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			q := board.AnswerRequest{Action: board.ActionOwnerFollowEnd, ActionID: ownerSendTestID("A-0123456789ab"),
				Payload: fmt.Sprintf(`{"follow_id":"follow-1","stop":%t}`, test.stop)}
			context := map[string]any{"end": "follow-1"}
			if test.result != "" {
				context["result"] = test.result
			}
			plan := ownerActionPlan{thread: "follow/follow-1", recipient: "worker", followResult: "result-1"}
			outcome := ownerFollowEndSpec().interpret(q, plan, ended(test.recordID, context), nil)
			if outcome.commit != test.commit {
				t.Fatalf("commit = %v, outcome %+v", outcome.commit, outcome)
			}
		})
	}
}

func TestOwnerFollowEndArgvAllowlist(t *testing.T) {
	valid := [][]string{
		{"amq", "owner", "unfollow", "follow-id", "--me", "user", "--json"},
		{"amq", "owner", "unfollow", "follow-id", "--stop", "--me", "user", "--json"},
	}
	for _, argv := range valid {
		if !allowlistedOwnerArgv(argv) {
			t.Fatalf("valid follow command refused: %v", argv)
		}
	}
	invalid := [][]string{
		{"amq", "owner", "unfollow", "follow-id", "--me", "worker", "--json"},
		{"amq", "owner", "unfollow", "follow-id", "--root", "/other", "--me", "user", "--json"},
		{"amq", "owner", "unfollow", "follow-id", "--stop", "--force", "--me", "user", "--json"},
	}
	for _, argv := range invalid {
		if allowlistedOwnerArgv(argv) {
			t.Fatalf("invalid follow command allowed: %v", argv)
		}
	}
}
