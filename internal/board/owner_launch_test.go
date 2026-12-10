package board

import "testing"

func TestDecodeOwnerLaunchActions(t *testing.T) {
	const id = "A-01c8f3a6-0123456789ab"
	for _, test := range []struct {
		name, body string
		want       bool
	}{
		{name: "close", body: `{"action":"close.session","action_id":"` + id + `","session":"collab","generation":"generation-1"}`, want: true},
		{name: "closed resume", body: `{"action":"resume.session","action_id":"` + id + `","session":"collab"}`, want: true},
		{name: "reboot resume", body: `{"action":"resume.session","action_id":"` + id + `","session":"collab","generation":"generation-1"}`, want: true},
		{name: "close needs generation", body: `{"action":"close.session","action_id":"` + id + `","session":"collab"}`},
		{name: "extra text", body: `{"action":"close.session","action_id":"` + id + `","session":"collab","generation":"g","text":"argv"}`},
		{name: "unrelated team payload", body: `{"action":"close.session","action_id":"` + id + `","session":"collab","generation":"g","payload":"{}"}`},
		{name: "unknown generation type", body: `{"action":"close.session","action_id":"` + id + `","session":"collab","generation":1}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, ok := decodeAnswer([]byte(test.body)); ok != test.want {
				t.Fatalf("decode = %t, want %t", ok, test.want)
			}
		})
	}
}

func TestOwnerLaunchReplayConfirmsOnlyMatchingTerminalOutcome(t *testing.T) {
	q := AnswerRequest{Action: ActionCloseSession, ActionID: "A-01c8f3a6-0123456789ab", Session: "collab"}
	record := OwnerActionRecord{State: OwnerLaunchDone, Terminal: true, Result: AnswerResult{ID: q.ActionID, ActionID: q.ActionID, Recipient: q.Session, Outcome: "closed"}}
	result, ok := OwnerLaunchReplay(q, record)
	if !ok || !result.Replayed || result.Outcome != "closed" {
		t.Fatalf("close replay = %+v, %t", result, ok)
	}
	q.Action = ActionResumeSession
	if _, ok := OwnerLaunchReplay(q, record); ok {
		t.Fatal("resume replay accepted a close result")
	}
}
