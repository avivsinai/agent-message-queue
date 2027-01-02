package board

import (
	"encoding/json"
	"fmt"
	"strconv"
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
	trust := TeamRequestTrust{TrustRequired: true, TrustProjectRoot: "/work/demo", TrustSeats: []TeamRequestSeat{{Handle: "claude", Argv: []string{"claude", "--dangerously-skip-permissions"}, BypassArgs: []string{"--dangerously-skip-permissions"}}}}
	if _, created, err := store.RequestTeamCreate(query, requester, "sha256:"+strings.Repeat("b", 64), now.Add(time.Hour), private, now, trust); err != nil || !created {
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
	if !strings.Contains(page.Summary, "This also trusts exactly this launch: /work/demo, 1 seats") || len(page.Notes) != 1 || !strings.Contains(page.Notes[0].Command, "--dangerously-skip-permissions") {
		t.Fatalf("trust subject = %+v", page)
	}
	var text strings.Builder
	writeInbox(&text, Inbox{Items: items}, now, true)
	if !strings.Contains(text.String(), "This also trusts exactly this launch: /work/demo, 1 seats") || !strings.Contains(text.String(), "claude: claude --dangerously-skip-permissions") {
		t.Fatalf("text trust subject = %s", text.String())
	}
	var concise strings.Builder
	writeInbox(&concise, Inbox{Items: items}, now, false)
	if !strings.Contains(concise.String(), "This also trusts exactly this launch: /work/demo, 1 seats") {
		t.Fatalf("concise team request text hides the trust subject: %s", concise.String())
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
	for _, want := range []string{`data-team-request="true"`, `data-answer-action="team.create"`, "Exact saved request (JSON)", newID, "Previous request " + oldID, "This also trusts exactly this launch: /work/demo, 1 seats", "--dangerously-skip-permissions", "bypass arguments"} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("rendered team request lacks %q", want)
		}
	}
	if strings.Contains(html.String(), "never-render-this") || strings.Contains(html.String(), "trust_token") {
		t.Fatal("private team request payload reached rendered HTML")
	}
	if strings.Contains(html.String(), "data-own-words autocomplete") {
		t.Fatal("team request exposes a free-text answer instead of its signed choices")
	}
}

func TestTeamRequestOutcomesLoadWithMessageEvidence(t *testing.T) {
	tests := []struct {
		name, state, outcome, want string
		openTeam                   bool
	}{
		{name: "complete", state: "complete", outcome: "created", want: "Created team alpha."},
		{name: "declined", state: OwnerActionRefused, outcome: "declined", want: "Declined. No team was created."},
		{name: "expired", state: "expired", outcome: "expired", want: "Expired before approval."},
		{name: "complete with open team", state: "complete", outcome: "created", want: "Created team alpha.", openTeam: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, project := acquisitionTestStore(t)
			now := time.Now().UTC()
			request := TeamCreateRequest{SchemaVersion: 1, Name: "alpha", Repository: "demo", Mission: "Do the work.", Coders: []TeamCreateCoder{{Model: "standard"}}}
			public, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			id := fmt.Sprintf("A-%08x-0123456789ab", now.Unix()/60)
			query := AnswerRequest{Action: ActionTeamCreate, ActionID: id, Payload: string(public)}
			requester := TeamRequester{Handle: "claude", Session: "session1", Root: store.BaseRoot, RootID: store.BaseRootID}
			record, _, err := store.RequestTeamCreate(query, requester, "sha256:"+strings.Repeat("a", 64), now.Add(time.Hour), json.RawMessage(`{"version":2}`), now)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.CommitOwnerAction(query, OwnerActionPending, test.state, AnswerResult{Outcome: test.outcome, OK: true}, record.Payload, true); err != nil {
				t.Fatal(err)
			}
			if test.openTeam {
				writeTeamRecordAt(t, store.BaseRoot, "alpha", "", now.Format(time.RFC3339Nano))
			}
			if err := store.Commit(t.Context(), Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}); err != nil {
				t.Fatal(err)
			}
			state, err := store.ReadView(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			model := state.ProjectFresh(DefaultConfig(), now, "test", Freshness{})
			if err := state.FillModel(t.Context(), &model, true); err != nil {
				t.Fatalf("load Inbox with a terminal team request: %v", err)
			}
			if len(model.Inbox.Answered) != 1 || !strings.Contains(model.Inbox.Answered[0].Answer, test.want) {
				t.Fatalf("answered rows = %+v", model.Inbox.Answered)
			}
			if test.openTeam {
				org := buildTeamOrg(model)
				if org == nil || len(org.Teams) != 1 || org.Teams[0].Session != "alpha" {
					t.Fatalf("Teams canvas after reload = %+v", org)
				}
			}
			var text strings.Builder
			if err := WriteViewText(&text, model, "inbox"); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text.String(), test.want) || strings.Contains(text.String(), "not read yet") {
				t.Fatalf("team outcome text = %s", text.String())
			}
			var html strings.Builder
			if err := WriteHTML(&html, model, ""); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(html.String(), test.want) || strings.Contains(html.String(), "not read yet") {
				t.Fatal("team outcome HTML has the wrong outcome or a message read status")
			}
		})
	}
}

func TestTeamRequestTrustNotesPreserveArgumentBoundaries(t *testing.T) {
	notes := teamRequestTrustNotes(TeamRequest{TeamRequestTrust: TeamRequestTrust{TrustSeats: []TeamRequestSeat{{Handle: "claude", Argv: []string{"claude", "--model", "a b"}, BypassArgs: []string{"--allow", "a b"}}}}})
	if len(notes) != 1 || notes[0].Command != "claude: claude --model 'a b' (bypass arguments: --allow 'a b')" {
		t.Fatalf("quoted trust command = %+v", notes)
	}
}

// Regression: exact-head review found a started team hid its resume warning.
func TestTeamRequestReceiptIncludesResumeWarning(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	now := requestNow
	request := TeamCreateRequest{SchemaVersion: 1, Name: "alpha", Repository: "demo", Mission: "Do the work.", Coders: []TeamCreateCoder{}}
	public, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("A-%08x-0123456789ab", now.Unix()/60)
	query := AnswerRequest{Action: ActionTeamCreate, ActionID: id, Payload: string(public)}
	requester := TeamRequester{Handle: "claude", Session: "session1", Root: store.BaseRoot, RootID: store.BaseRootID}
	if _, created, err := store.RequestTeamCreate(query, requester, "sha256:"+strings.Repeat("a", 64), now.Add(time.Hour), json.RawMessage(`{"version":2}`), now); err != nil || !created {
		t.Fatalf("new request: created=%t err=%v", created, err)
	}
	model := Model{GeneratedAt: now, PublishedAt: now, Generation: 1, Config: DefaultConfig()}
	buildInbox(&model, Snapshot{BaseRoot: store.BaseRoot, labelKey: store.labelKey}, nil, nil, nil, DefaultConfig(), now, 0, projectIdentityCache{})
	var html strings.Builder
	if err := writeLiveHTML(&html, model, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	const browser = `
function bytes(value) { return Uint8Array.from(Buffer.from(value)).buffer; }
window.PublicKeyCredential = function () {};
context.navigator.credentials = {get: async function () { return {rawId: bytes("cred"), response: {clientDataJSON: bytes("client"), authenticatorData: bytes("auth"), signature: bytes("signature")}}; }};
Object.assign(context, {AbortController, atob, btoa});
`
	for _, test := range []struct{ name, reason string }{
		{name: "ordinary success"},
		{name: "resume warning", reason: "The team runs. Its next resume asks for approval once at the computer. Cause: dry-run failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			runServedPageIn(t, html.String(), browser, answerCardJS+`
  respond = url => url === "signoff/challenge" ? {status: 200, body: {nonce: "nonce", challenge: "AAAA", credential_ids: ["Y3JlZA"], rp_id: "localhost"}} : {status: 200, body: {ok: true, id: "notice", outcome: "created", reason: `+strconv.Quote(test.reason)+`}};
  const row = card(`+strconv.Quote(id)+`), send = row.querySelector("[data-answer]");
  choose(pick(row, "Approve"));
  fire("click", send);
  await settle(); await settle(); await settle(); await settle(); await settle();
  const receipt = row.querySelector(".answer-receipt-line").textContent;
  const spoken = document.getElementById("announce").textContent;
  assert.strictEqual(row.dataset.delivery, "sent", "delivery=" + row.dataset.delivery + " receipt=" + receipt + " spoken=" + spoken);
  assert.ok(receipt.startsWith("Team created"), "receipt=" + receipt + " spoken=" + spoken);
  assert.ok(!receipt.includes("undefined") && !spoken.includes("undefined"), "the receipt contains an empty value");
  if (`+strconv.Quote(test.reason)+`) {
    assert.ok(receipt.includes(`+strconv.Quote(test.reason)+`), "visible receipt dropped the warning: " + receipt);
    assert.ok(spoken.includes(`+strconv.Quote(test.reason)+`), "spoken receipt dropped the warning: " + spoken);
  } else {
    assert.ok(!receipt.includes("Cause:") && !spoken.includes("Cause:"), "ordinary success gained a warning");
  }
`)
		})
	}
}

// Regression: the exact-head review found Check again mislabeled as Decline team.
func TestTeamRequestInboxShowsRecoveryWithCheckAgain(t *testing.T) {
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
	if page.QuestionKey != id || len(page.Options) != 1 || page.Options[0].Label != TeamRequestCheckAgain || page.NoAnswer != "" || !strings.Contains(page.Title, "Approved, start not confirmed") {
		t.Fatalf("recovery card = %+v", page)
	}
	model := Model{GeneratedAt: now, Config: DefaultConfig()}
	buildInbox(&model, Snapshot{BaseRoot: store.BaseRoot, labelKey: store.labelKey}, nil, nil, nil, DefaultConfig(), now, 0, projectIdentityCache{})
	var html strings.Builder
	if err := writeLiveHTML(&html, model, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "Approved, start not confirmed") || !strings.Contains(html.String(), "Check again") {
		t.Fatal("recovery instructions are not rendered")
	}
	if !strings.Contains(html.String(), `data-question="`+id+`"`) {
		t.Fatal("recovery card has no answer binding")
	}
	if strings.Contains(html.String(), "data-own-words autocomplete") {
		t.Fatal("team request recovery exposes a second free-text answer path")
	}
	runServedPage(t, html.String(), answerCardJS+`
  const row = card(`+strconv.Quote(id)+`), send = row.querySelector("[data-answer]");
  choose(pick(row, "Check again"));
  assert.strictEqual(send.textContent, "Check team start");
`)
}

func TestTeamRequestInboxStartingOffersCheckAgain(t *testing.T) {
	store, _ := acquisitionTestStore(t)
	now := time.Now().UTC()
	request := TeamCreateRequest{SchemaVersion: 1, Name: "alpha", Repository: "demo", Mission: "Do the work.", Coders: []TeamCreateCoder{}}
	public, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("A-%08x-0123456789ab", now.Unix()/60)
	q := AnswerRequest{Action: ActionTeamCreate, ActionID: id, Payload: string(public)}
	record, _, err := store.RequestTeamCreate(q, TeamRequester{Handle: "claude", Root: store.BaseRoot, RootID: store.BaseRootID},
		"sha256:"+strings.Repeat("a", 64), now.Add(time.Hour), json.RawMessage(`{"version":2}`), now)
	if err != nil {
		t.Fatal(err)
	}
	result := AnswerResult{Outcome: "starting", Reason: "Claude seat alpha-lead waits at its folder trust prompt. Answer that prompt in the seat's terminal."}
	if err := store.CommitOwnerAction(q, OwnerActionPending, TeamRequestStarting, result, record.Payload, false); err != nil {
		t.Fatal(err)
	}
	items, answered, err := teamRequestInbox(Snapshot{BaseRoot: store.BaseRoot, labelKey: store.labelKey}, now)
	if err != nil || len(items) != 1 || len(answered) != 0 {
		t.Fatalf("starting projection: items=%d answered=%d err=%v", len(items), len(answered), err)
	}
	page := buildInboxItem(items[0], now)
	if len(page.Options) != 1 || page.Options[0].Label != TeamRequestCheckAgain || !strings.Contains(page.Title, "starting") || page.Summary != result.Reason {
		t.Fatalf("starting card = %+v", page)
	}
	if page.Options[0].Summary != "Check the seats again. Launch nothing." {
		t.Fatalf("Check again help = %q", page.Options[0].Summary)
	}
	latest, found, err := store.ReadOwnerAction(id)
	if err != nil || !found || !teamRequestAnswerable(latest) {
		t.Fatalf("starting request is not answerable: %+v, %t, %v", latest, found, err)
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
	record.State = "refused"
	record.Result = AnswerResult{Outcome: "start_failed", Reason: "Seat alpha-lead exited during startup."}
	if got := teamRequestOutcomeWords(record); !strings.Contains(got, "Startup failed") || !strings.Contains(got, "alpha-lead") || strings.Contains(got, "No new team action") {
		t.Fatalf("failed startup outcome = %q", got)
	}
}
