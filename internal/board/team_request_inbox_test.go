package board

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestTeamRequestInboxShowsPublicPlanWithoutPrivatePayload(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	now := time.Now().UTC()
	request := TeamCreateRequest{SchemaVersion: 1, Name: "alpha", Repository: "demo", Mission: "Do the work.", Coders: []TeamCreateCoder{{Model: "standard"}}}
	public, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	requester := TeamRequester{Handle: "claude", Session: "session1", Root: store.BaseRoot, RootID: store.BaseRootID}
	private := json.RawMessage(`{"version":2,"trust_token":"never-render-this"}`)
	oldID := fmt.Sprintf("A-%08x-0123456789ab", now.Add(-time.Hour).Unix()/60)
	oldQuery := AnswerRequest{Action: ActionTeamCreate, ActionID: oldID, Payload: string(public)}
	old, _, err := store.RequestTeamCreate(oldQuery, requester, "sha256:"+strings.Repeat("a", 64), now.Add(2*time.Hour), private, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CommitOwnerAction(oldQuery, OwnerActionPending, "refused", AnswerResult{Outcome: "declined", Reason: "not this plan", OK: true}, old.Payload, true); err != nil {
		t.Fatal(err)
	}
	newID := fmt.Sprintf("A-%08x-abcdefabcdef", now.Unix()/60)
	query := AnswerRequest{Action: ActionTeamCreate, ActionID: newID, Payload: string(public)}
	if _, created, err := store.RequestTeamCreate(query, requester, "sha256:"+strings.Repeat("b", 64), now.Add(time.Hour), private, now); err != nil || !created {
		t.Fatalf("new request: created=%t err=%v", created, err)
	}
	items, answered, err := teamRequestInbox(Snapshot{BaseRoot: store.BaseRoot, labelKey: store.labelKey}, now)
	if err != nil || len(items) != 1 || len(answered) != 1 {
		t.Fatalf("projection: items=%d answered=%d err=%v", len(items), len(answered), err)
	}
	item := items[0]
	if item.ID != newID || item.displayedDigest != "sha256:"+strings.Repeat("b", 64) || item.teamRequestPrevious == "" {
		t.Fatalf("open item = %+v", item)
	}
	page := buildInboxItem(item, now)
	if page.QuestionKey != newID || page.QuestionDigest != item.displayedDigest || page.AnswerAction != ActionTeamCreate || !page.TeamRequest {
		t.Fatalf("page binding = %+v", page)
	}
	if page.TeamRequestJSON != string(public) {
		t.Fatalf("public request changed:\n%s\n%s", page.TeamRequestJSON, public)
	}
	encoded, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"never-render-this", store.BaseRoot, store.BaseRootID, "trust_token"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("private value %q reached page JSON: %s", secret, encoded)
		}
	}
	if !strings.Contains(answered[0].Answer, "Declined") || !strings.Contains(item.teamRequestPrevious, oldID) {
		t.Fatalf("terminal/prior denial = %+v / %q", answered[0], item.teamRequestPrevious)
	}
	model := Model{GeneratedAt: now, Config: DefaultConfig()}
	buildInbox(&model, Snapshot{BaseRoot: store.BaseRoot, labelKey: store.labelKey}, nil, nil, nil, DefaultConfig(), now, 0, projectIdentityCache{})
	var html strings.Builder
	if err := writeLiveHTML(&html, model, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data-team-request="true"`, `data-answer-action="team.create"`, "Exact saved request (JSON)", newID, "Previous request " + oldID} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("rendered team request lacks %q", want)
		}
	}
	if strings.Contains(html.String(), "never-render-this") || strings.Contains(html.String(), "trust_token") {
		t.Fatal("private team request payload reached rendered HTML")
	}
}

func TestTeamRequestInboxShowsRecoveryWithoutAnswerControls(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	now := time.Now().UTC()
	request := TeamCreateRequest{SchemaVersion: 1, Name: "alpha", Repository: "demo", Mission: "Do the work.", Coders: []TeamCreateCoder{{Model: "standard"}}}
	public, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("A-%08x-0123456789ab", now.Unix()/60)
	q := AnswerRequest{Action: ActionTeamCreate, ActionID: id, Payload: string(public)}
	record, _, err := store.RequestTeamCreate(q, TeamRequester{Handle: "claude", Session: "session1", Root: store.BaseRoot, RootID: store.BaseRootID},
		"sha256:"+strings.Repeat("a", 64), now.Add(time.Hour), json.RawMessage(`{"version":2}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CommitOwnerAction(q, OwnerActionPending, "launch-prepared", AnswerResult{Indeterminate: true}, record.Payload, false); err != nil {
		t.Fatal(err)
	}
	items, answered, err := teamRequestInbox(Snapshot{BaseRoot: store.BaseRoot, labelKey: store.labelKey}, now)
	if err != nil || len(items) != 1 || len(answered) != 0 {
		t.Fatalf("recovery projection: items=%d answered=%d err=%v", len(items), len(answered), err)
	}
	item := items[0]
	page := buildInboxItem(item, now)
	if page.QuestionKey != "" || len(page.Options) != 0 || !strings.Contains(page.NoAnswer, "amq team new --action-id "+id) || !strings.Contains(page.Summary, "launch-prepared") {
		t.Fatalf("recovery card = %+v", page)
	}
	model := Model{GeneratedAt: now, Config: DefaultConfig()}
	buildInbox(&model, Snapshot{BaseRoot: store.BaseRoot, labelKey: store.labelKey}, nil, nil, nil, DefaultConfig(), now, 0, projectIdentityCache{})
	var html strings.Builder
	if err := writeLiveHTML(&html, model, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "needs recovery") || !strings.Contains(html.String(), "No further board approval is available") {
		t.Fatal("recovery instructions are not rendered")
	}
	if strings.Contains(html.String(), `data-question-key="`+id+`"`) {
		t.Fatal("recovery card still has an answer binding")
	}
}

func TestTeamRequestInboxUnreadableJournalIsVisible(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	if _, err := store.writeFile("owner-actions/not-json.txt", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A malformed valid-ID record is an owner-visible read failure, not an
	// empty Inbox. The unrelated filename above must not trigger it.
	id := ownerSendStoreActionID("0123456789ab")
	if _, err := store.writeFile("owner-actions/"+id+".json", []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	items, _, err := teamRequestInbox(Snapshot{BaseRoot: store.BaseRoot, labelKey: store.labelKey}, time.Now())
	if err != nil || len(items) != 1 || items[0].ID != "team-requests-unavailable" || items[0].NoAnswer == "" {
		t.Fatalf("unreadable projection = %+v, %v", items, err)
	}
}

func TestTeamRequestOutcomeDoesNotClaimUnconfirmedNotice(t *testing.T) {
	record := OwnerActionRecord{State: "complete", Result: AnswerResult{Outcome: "created"}, TeamRequest: &TeamRequest{Request: TeamCreateRequest{Name: "alpha"}}}
	if got := teamRequestOutcomeWords(record); strings.Contains(got, "was notified") || !strings.Contains(got, "not confirmed") {
		t.Fatalf("unconfirmed notice outcome = %q", got)
	}
	record.TeamRequest.NoticeID = "notice-one"
	if got := teamRequestOutcomeWords(record); !strings.Contains(got, "was notified") {
		t.Fatalf("confirmed notice outcome = %q", got)
	}
}
