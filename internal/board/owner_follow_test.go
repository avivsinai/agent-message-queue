package board

import (
	"strings"
	"testing"
	"time"
)

func TestOwnerFollowReadFailureRetainsLastKnownRows(t *testing.T) {
	for _, test := range []struct {
		name   string
		result Result
	}{
		{name: "source failure", result: Result{Status: StatusDegraded, ReadFailed: true}},
		{name: "decisive evidence failure", result: Result{Status: StatusOK, FollowReadErrors: []FollowReadError{{Session: "s1", Agent: "builder", Reason: "decisive follow evidence could not be read"}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, project := acquisitionTestStore(t)
			now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
			follow := OwnerFollow{ID: "follow-1", Writer: "builder", Session: "s1", Kind: "subject", Subject: "Ship it", State: "following", Since: now.Add(-time.Minute)}
			if err := store.Commit(t.Context(), Acquisition{ProjectID: project, Input: Input{
				Dir: store.BaseRoot, Now: now, Results: []NamedResult{{Name: "amq", Result: Result{
					Status: StatusOK, ObservedAt: now, Follows: []OwnerFollow{follow}, FollowsRead: true,
				}}},
			}}); err != nil {
				t.Fatal(err)
			}
			failed := now.Add(time.Second)
			test.result.ObservedAt = failed
			if err := store.Commit(t.Context(), Acquisition{ProjectID: project, Input: Input{
				Dir: store.BaseRoot, Now: failed, Results: []NamedResult{{Name: "amq", Result: test.result}},
			}}); err != nil {
				t.Fatal(err)
			}
			state, err := store.ReadView(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			model := state.Project(DefaultConfig(), failed, "test")
			if len(model.Inbox.Follows) != 1 || model.Inbox.Follows[0].ID != follow.ID {
				t.Fatalf("last-known follows = %+v", model.Inbox.Follows)
			}
			if !strings.Contains(model.Inbox.FollowReadError, "Showing last known rows") {
				t.Fatalf("follow read error = %q", model.Inbox.FollowReadError)
			}
		})
	}
}

func TestOwnerFollowRecordsDoNotDuplicatePlainMessages(t *testing.T) {
	at := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	messages := map[string]Message{}
	for _, id := range []string{"follow-1", "result-1", "plain-1"} {
		messages[id] = Message{Key: id, ID: id, Session: "s1", Thread: "follow/follow-1", From: "builder", To: []string{reservedHuman}, Kind: "status", Created: at}
	}
	open, dismissed, more := ownerMessages(
		Snapshot{Messages: messages},
		&Model{Gates: []Gate{{Session: "s1", OpenCount: 3}}},
		Inbox{Follows: []OwnerFollow{{ID: "follow-1", ResultID: "result-1"}}},
	)
	if len(open) != 1 || open[0].Key != "plain-1" || len(dismissed) != 0 || len(more) != 0 {
		t.Fatalf("open = %+v, dismissed = %+v, more = %+v", open, dismissed, more)
	}
}

func TestOwnerFollowHTMLShowsEvidenceAndWriteControls(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	model := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{
		FollowReadError: "follow records could not be read. Showing last known rows.",
		Follows: []OwnerFollow{{
			ID: "follow-1", Writer: "builder", Session: "s1", Kind: "subject", Subject: "Ship it", State: "result",
			Since: now.Add(-time.Hour), RequestBody: "Please ship it", ResultID: "result-1",
			ResultFrom: "builder", ResultAt: now, ResultBody: "Shipped and verified",
		}, {
			ID: "follow-2", Writer: "builder", Agent: "reviewer", Session: "s1", Kind: "request", Subject: "Review fix", State: "cannot_tell",
			Since: now.Add(-time.Hour), RequestBody: "Review the fix", Reason: "decisive evidence is unreadable",
		}, {
			ID: "follow-3", Writer: "builder", Session: "s1", Kind: "subject", Subject: "Build it", State: "following",
			Since: now.Add(-time.Hour), RequestBody: "Build it",
		}},
	}}
	var out strings.Builder
	if err := writeLiveHTML(&out, model, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{
		"Tell me when done", "Showing last known rows", "Please ship it", "Shipped and verified",
		"Done", "In progress", "Cannot tell", "decisive evidence is unreadable", "Got it", "Stop",
		`data-result-id="result-1"`, `data-stop="false"`, `data-stop="true"`, "builder</strong>@s1", "reviewer</strong>@s1", "promised", "asked",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("follow HTML lacks %q", want)
		}
	}
	if strings.Contains(html, "Result ID") || strings.Contains(html, "follow-open-label") {
		t.Error("follow HTML exposes internal labels")
	}
	if got := strings.Count(html, `class="btn follow-end`); got != 3 {
		t.Errorf("follow action buttons = %d, want one for each of three rows", got)
	}
}

func TestDecodeOwnerFollowEndRejectsBrowserRouting(t *testing.T) {
	valid := AnswerRequest{Action: ActionOwnerFollowEnd, ActionID: "A-01c97bd7-0123456789ab", Payload: `{"follow_id":"follow-1","stop":true}`}
	decoded, ok := DecodeOwnerFollowEnd(valid)
	if !ok || decoded.FollowID != "follow-1" || !decoded.Stop {
		t.Fatalf("valid payload = %+v, %v", decoded, ok)
	}
	tests := []AnswerRequest{
		{Action: ActionOwnerFollowEnd, ActionID: valid.ActionID, Payload: `{"follow_id":"follow-1","session":"other"}`},
		{Action: ActionOwnerFollowEnd, ActionID: valid.ActionID, Payload: `{"follow_id":"follow-1"} {}`},
		{Action: ActionOwnerFollowEnd, ActionID: valid.ActionID, Payload: `{"follow_id":"../other"}`},
		{Action: ActionOwnerFollowEnd, ActionID: valid.ActionID, Payload: `{"stop":true}`},
		{Action: ActionOwnerFollowEnd, ActionID: valid.ActionID, Payload: `{"follow_id":"follow-1","stop":true}`, Session: "other"},
		{Action: ActionOwnerFollowEnd, ActionID: valid.ActionID, Payload: `{"follow_id":"follow-1","stop":true}`, Handle: "builder"},
	}
	for _, request := range tests {
		if _, ok := DecodeOwnerFollowEnd(request); ok {
			t.Errorf("accepted unsafe request: %+v", request)
		}
	}
}
