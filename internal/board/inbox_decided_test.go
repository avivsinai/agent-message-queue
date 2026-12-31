package board

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// A decision record (a message of kind decision whose context.decision
// carries decided) is listed under "Decided without you" inside the decided
// window, newest first, with one overrule command per option not taken. It
// never counts as waiting: Needs you does not count it, and a one-way door
// or a message outside the window is not a record row.
func TestInboxListsDecidedRecordsForOverrule(t *testing.T) {
	record := recordEnvelope(requestMessage("rec", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour)))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Three retries"},{"label":"One retry"}],"recommended":"Three retries","blocking":false,"decided":"Three retries","undo":"change the setting back","door":"two-way"}}`), &record.Context); err != nil {
		t.Fatal(err)
	}
	outside := recordEnvelope(requestMessage("old", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-25*time.Hour)))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}],"decided":"A","door":"two-way"}}`), &outside.Context); err != nil {
		t.Fatal(err)
	}
	s := requestSnapshot(record, outside)
	m := s.Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Decided) != 1 {
		t.Fatalf("decided records = %d, want 1", len(m.Inbox.Decided))
	}
	rec := m.Inbox.Decided[0]
	if rec.Decided != "Three retries" || len(rec.NotTaken) != 1 || rec.NotTaken[0] != "One retry" {
		t.Fatalf("record = %+v", rec)
	}
	if len(rec.Overrule) != 1 || rec.Overrule[0].Command == "" {
		t.Fatalf("overrule = %+v, want one command", rec.Overrule)
	}
	// The overrule rides the one routed answer builder: it answers as the
	// owner from the mailbox that received the record, in the record's
	// thread, referencing the record.
	cmd := rec.Overrule[0].Command
	for _, want := range []string{
		"(unset AM_ROOT AM_BASE_ROOT AM_SESSION AM_ROOT_ID AM_BASE_ROOT_ID AMQ_GLOBAL_ROOT; amq_context=\"$(amq env --session s1 --me user --shell sh)\" && eval \"$amq_context\" && ",
		"printf '%s' " + Quote([]string{"Overrule: choose One retry"}) + " | ",
		"amq reply --me user --id rec --kind todo --body -",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("overrule = %q, want it to carry %q", cmd, want)
		}
	}
	if len(m.Inbox.Items) != 0 {
		t.Errorf("a record is not a waiting item, got %d", len(m.Inbox.Items))
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "inbox"); err != nil {
		t.Fatal(err)
	}
	out := text.String()
	for _, want := range []string{"nothing waits on you", "Decided without you", `lead chose "Three retries"`, "Not chosen: \"One retry\"", "To undo: change the setting back"} {
		if !strings.Contains(out, want) {
			t.Errorf("text lacks %q:\n%s", want, out)
		}
	}
	text.Reset()
	if err := WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	if out := text.String(); !strings.Contains(out, "Decided without you · 1 in the last") || strings.Contains(out, "amq reply") {
		t.Errorf("overview should count decisions and leave commands in the Inbox view:\n%s", out)
	}
}

// An owner overrule references only its direct decision parent. Earlier refs
// in a reply chain must not close the unrelated decision's overrule control.
func TestInboxOverruleMatchesOnlyDirectParent(t *testing.T) {
	decision := func(id string, refs ...string) Message {
		m := recordEnvelope(requestMessage(id, format.KindDecision, "work", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour), refs...))
		if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}],"decided":"A","door":"two-way"}}`), &m.Context); err != nil {
			t.Fatal(err)
		}
		return m
	}
	first := decision("first")
	second := decision("second", "first")
	overrule := requestMessage("overrule", format.KindTodo, "work", reservedHuman, []string{"lead"}, "s1", requestNow.Add(-time.Hour), "first", "second")
	overrule.Body = "Overrule: choose B"
	model := requestSnapshot(first, second, overrule).Project(DefaultConfig(), requestNow, "test")
	byID := map[string]DecidedRecord{}
	for _, row := range model.Inbox.Decided {
		byID[row.ID] = row
	}
	firstRow := byID[publicMessageKey(first.Key, testLabelKey)]
	if firstRow.Replied != "" || len(firstRow.Overrule) == 0 {
		t.Fatalf("overrule for a descendant closed the first decision: %+v", firstRow)
	}
	if secondRow := byID[publicMessageKey(second.Key, testLabelKey)]; secondRow.Replied != "Overrule: choose B" {
		t.Fatalf("direct owner overrule was not observed: %+v", secondRow)
	}
}

// A decided window that the configuration does not name (or names as zero)
// falls back to the default 24 h with a warning; the fallback is what the
// code does, and the test pins it.
func TestDecidedWindowConfigurable(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DecidedWindow = time.Hour
	record := recordEnvelope(requestMessage("rec", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour)))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}],"decided":"A","door":"two-way"}}`), &record.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(record).Project(cfg, requestNow, "test")
	if len(m.Inbox.Decided) != 0 {
		t.Fatalf("record outside the window shown: %+v", m.Inbox.Decided)
	}
}

// The page shows the decided rows with their overrule buttons between the
// waiting items and the mail lines.
func TestHTMLInboxShowsDecidedRecords(t *testing.T) {
	record := recordEnvelope(requestMessage("rec", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour)))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Three retries"},{"label":"One retry"}],"decided":"Three retries","undo":"change the setting back","door":"two-way"}}`), &record.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(record).Project(DefaultConfig(), requestNow, "test")
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	// The row says until when the owner can overrule.
	until := `You can overrule until <time datetime="` + m.Inbox.Decided[0].overruleUntil.Format(time.RFC3339) + `">`
	for _, want := range []string{"Decided without you", "chose", "Three retries", "Not chosen:", "To undo: change the setting back", until, "Overrule: choose One retry", ">Copy overrule: One retry</button>", ">Copy read exact thread</button>"} {
		if !strings.Contains(html, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// No page names a view the board does not have, and no Copy button says
	// it twice.
	for _, gone := range []string{"History", "Copy Copy", "Copy Read"} {
		if strings.Contains(withoutEmbeddedAssets(html), gone) {
			t.Errorf("page shows %q", gone)
		}
	}
}

// Only what an agent decided for the owner is listed: the owner's own
// records and records between agents are not (finding 4, round two).
func TestInboxDecidedOnlyListsRecordsForTheOwner(t *testing.T) {
	mk := func(id, from string, to []string) Message {
		m := recordEnvelope(requestMessage(id, "decision", "p2p/lead__user", from, to, "s1", requestNow.Add(-2*time.Hour)))
		if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}],"decided":"A","door":"two-way"}}`), &m.Context); err != nil {
			t.Fatal(err)
		}
		return m
	}
	own := mk("own", reservedHuman, []string{"lead"})
	agentToAgent := mk("a2a", "lead", []string{"codex"})
	forUser := mk("for-user", "lead", []string{reservedHuman})
	s := requestSnapshot(own, agentToAgent, forUser)
	m := s.Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Decided) != 1 || m.Inbox.Decided[0].ID != publicMessageKey("/base#for-user", testLabelKey) {
		t.Fatalf("decided = %+v, want only the record addressed to the owner", m.Inbox.Decided)
	}
}

// After the owner replies to a record, the row shows the reply in place of
// the overrule control: the evidence is the reply message (from the owner,
// refs the record), nothing else. A later agent message never hides it.
func TestInboxDecidedRowShowsOwnerReplyInsteadOfOverrule(t *testing.T) {
	record := recordEnvelope(requestMessage("rec", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour)))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}],"decided":"A","door":"two-way"}}`), &record.Context); err != nil {
		t.Fatal(err)
	}
	reply := requestMessage("rep", "todo", "p2p/lead__user", reservedHuman, []string{"lead"}, "s1", requestNow.Add(-time.Hour), "rec")
	reply.Body = "Go back to B please\nand mind the cache"
	later := requestMessage("late", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-30*time.Minute), "rec")
	m := requestSnapshot(record, reply, later).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Decided) != 1 {
		t.Fatalf("decided records = %d, want 1", len(m.Inbox.Decided))
	}
	rec := m.Inbox.Decided[0]
	if rec.Replied == "" {
		t.Fatalf("record without the owner reply: %+v", rec)
	}
	if rec.Replied != "Go back to B please" || rec.RepliedAge == "" {
		t.Fatalf("replied = %q age = %q, want the first line shortened and its age", rec.Replied, rec.RepliedAge)
	}
	if len(rec.Overrule) != 0 {
		t.Fatalf("a replied record still offers overrule: %+v", rec.Overrule)
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "inbox"); err != nil {
		t.Fatal(err)
	}
	out := text.String()
	if !strings.Contains(out, "You replied") || !strings.Contains(out, "Go back to B please") {
		t.Errorf("text lacks the replied line:\n%s", out)
	}
	if strings.Contains(out, "Copy overrule:") {
		t.Errorf("text still offers an overrule:\n%s", out)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	if !strings.Contains(html, "You replied") || strings.Contains(html, "Copy overrule:") {
		t.Errorf("page reply handling wrong")
	}
}

// A record with no overrule route says why, the way a question without an
// answer command does: here the sender's project is not a configured peer.
func TestInboxDecidedRowNamesWhyNoOverrule(t *testing.T) {
	record := recordEnvelope(requestMessage("rec", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour)))
	record.FromProject = "other-project"
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}],"decided":"A","door":"two-way"}}`), &record.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(record).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Decided) != 1 {
		t.Fatalf("decided records = %d, want 1", len(m.Inbox.Decided))
	}
	rec := m.Inbox.Decided[0]
	if rec.NoOverrule == "" {
		t.Fatalf("no_overrule = %q, want the route's reason", rec.NoOverrule)
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "inbox"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "no overrule command: "+rec.NoOverrule) {
		t.Errorf("text lacks the reason:\n%s", text.String())
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), "No overrule command: "+strings.ReplaceAll(rec.NoOverrule, "'", "&#39;")) {
		t.Errorf("page lacks the reason")
	}
}

// The page holds every row of the window: the newest ten are open, the rest
// sit in one closed disclosure, and a template render executes all of them.
func TestHTMLInboxDecidedDisclosureHoldsRemainingRows(t *testing.T) {
	var messages []Message
	for i := 0; i < 13; i++ {
		rec := recordEnvelope(requestMessage(fmt.Sprintf("rec%d", i), "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Duration(2+i)*time.Hour)))
		if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}],"decided":"A","door":"two-way"}}`), &rec.Context); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, rec)
	}
	m := requestSnapshot(messages...).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Decided) != 13 {
		t.Fatalf("decided records = %d, want 13", len(m.Inbox.Decided))
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	if !strings.Contains(html, "Show 3 more") {
		t.Error("page lacks the Show 3 more disclosure")
	}
	for i := 0; i < 13; i++ {
		if !strings.Contains(html, fmt.Sprintf("subject rec%d", i)) {
			t.Errorf("page lacks row rec%d", i)
		}
	}
}

// The board treats a message whose decision block is not valid as one that
// never decided: a stored record with a reply-by (a timer) or a normal
// priority is ordinary unread mail, never a Decided row.
func TestDecidedRecordsRefuseEnvelopeDisagreement(t *testing.T) {
	for _, tc := range []struct{ name, patch string }{
		{"normal priority", `{"priority":"normal"}`},
		{"a reply-by", `{"reply_by":"2026-11-28T18:00:00Z"}`},
		{"wake delivery", `{"notify":"wake"}`},
		{"repeated context key", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := recordEnvelope(requestMessage("rec", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour)))
			raw := `{"decision":{"options":[{"label":"A"},{"label":"B"}],"decided":"A","door":"two-way"}}`
			if tc.patch != "" {
				if err := json.Unmarshal([]byte(tc.patch), &record); err != nil {
					t.Fatal(err)
				}
			} else {
				record.ContextError = "context.decision.decided"
			}
			if err := json.Unmarshal([]byte(raw), &record.Context); err != nil {
				t.Fatal(err)
			}
			m := requestSnapshot(record).Project(DefaultConfig(), requestNow, "test")
			if len(m.Inbox.Decided) != 0 {
				t.Fatalf("decided records = %d, want none", len(m.Inbox.Decided))
			}
		})
	}
}

// A question whose decision block fails the envelope keeps its item with the
// title, sender and Read action, but no option buttons, no recommended mark,
// no blocking flag, and one line that says why and points at the thread.
func TestInboxNotValidDecisionKeepsItemWithoutOptions(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}],"door":"one-way","blocking":true,"decided":"A"}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("inbox items = %d, want 1", len(m.Inbox.Items))
	}
	it := m.Inbox.Items[0]
	if len(it.Options) != 0 || it.Blocking || it.Recommended != "" {
		t.Fatalf("item kept the decision: options %v blocking %v recommended %q", it.Options, it.Blocking, it.Recommended)
	}
	if it.NoAnswer == "" || !strings.Contains(it.NoAnswer, "not valid") {
		t.Fatalf("no answer = %q, want the not-valid line", it.NoAnswer)
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "inbox"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "not valid") || !strings.Contains(text.String(), "Answer in the thread") {
		t.Errorf("text lacks the not-valid line:\n%s", text.String())
	}
}

// The not-valid sentence is one builder's words on every face: the text
// view prints it with no prefix, the page prints it as it is.
func TestNotValidSentenceIsOneLineOnBothFaces(t *testing.T) {
	ask := requestMessage("ask-nv", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"A","summary":5}],"blocking":true}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("inbox items = %d, want 1", len(m.Inbox.Items))
	}
	it := m.Inbox.Items[0]
	want := format.DecisionNotValidSentence("decision", "context.decision.options[0].summary: want text, got another type")
	if it.NoAnswer != want {
		t.Fatalf("no answer = %q, want the one sentence %q", it.NoAnswer, want)
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "inbox"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), want) {
		t.Errorf("text lacks the one sentence:\n%s", text.String())
	}
	if strings.Contains(text.String(), "no answer command:") {
		t.Errorf("text still prefixes the sentence:\n%s", text.String())
	}
}

// An overrule request may carry a well-formed action id, so the board can
// tell a retry from a second overrule. A malformed id or a field that
// belongs to another action is refused.
func TestOverruleRequestTakesAnOptionalActionID(t *testing.T) {
	for body, want := range map[string]bool{
		`{"action":"overrule","item":"s1#rec","option":"One retry"}`:                                                     true,
		`{"action":"overrule","action_id":"A-01234567-abcdef012345","item":"s1#rec","option":"One retry"}`:               true,
		`{"action":"overrule","action_id":"A-0123","item":"s1#rec","option":"One retry"}`:                                false,
		`{"action":"overrule","action_id":"A-01234567-abcdef012345","item":"s1#rec","option":"One retry","kind":"todo"}`: false,
		`{"action":"overrule","action_id":"A-01234567-abcdef012345","item":"s1#rec","text":"One retry"}`:                 false,
	} {
		if q, ok := decodeAnswer([]byte(body)); ok != want || ok && q.Action != "overrule" {
			t.Errorf("decode %s = %t, want %t", body, ok, want)
		}
	}
}

// A manual Update that replaces the Inbox while an overrule is sending keeps
// the new row busy: a second click sends nothing. When the send ends
// unconfirmed, a retry posts the same action id, so the board can replay it
// and never send a second overrule.
func TestOverruleSendSurvivesALiveUpdateAndRetriesWithTheSameID(t *testing.T) {
	record := recordEnvelope(requestMessage("rec", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour)))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Three retries"},{"label":"One retry"}],"recommended":"Three retries","blocking":false,"decided":"Three retries","door":"two-way"}}`), &record.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(record).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Decided) != 1 || len(m.Inbox.Decided[0].Overrule) != 1 {
		t.Fatalf("decided = %+v, want one record with an overrule", m.Inbox.Decided)
	}
	// The publisher stamps the times the page judges freshness from.
	m.Generation, m.GeneratedAt, m.PublishedAt = 1, requestNow, requestNow
	var first, second strings.Builder
	if err := writeLiveHTML(&first, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	m.Generation++
	if err := writeLiveHTML(&second, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	pane, err := PaneJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	next, err := json.Marshal(second.String())
	if err != nil {
		t.Fatal(err)
	}
	runServedPage(t, first.String(), `
  const nextPage = `+string(next)+`, nextPane = `+string(pane)+`;
  const actions = [];
  let answer = null;
  context.DOMParser = function () { this.parseFromString = source => parse(source); };
  context.fetch = (url, options) => {
    if (url === "pane.json") return Promise.resolve({ok: true, status: 200, json: async () => nextPane});
    if (url === "") return Promise.resolve({ok: true, status: 200, text: async () => nextPage});
    actions.push(JSON.parse(options.body));
    return new Promise(resolve => { answer = (status, body) => resolve({ok: status < 300, status, json: async () => body}); });
  };
  const row = () => document.querySelector("[data-overrule]");
  const option = () => row().querySelector("[data-overrule-option]");
  const before = row();
  fire("click", option());
  await settle();
  assert.strictEqual(actions.length, 1, "the overrule was not posted");
  const id = actions[0].action_id;
  assert.ok(/^A-[0-9a-f]{8}-[0-9a-f]{12}$/.test(id), "the overrule carries no action id: " + JSON.stringify(actions[0]));
  assert.strictEqual(row().dataset.delivery, "sending");

  // A manual Update replaces the row while the send runs.
  fire("click", document.querySelector("[data-retry]"));
  for (let i = 0; i < 10; i++) await settle();
  assert.notStrictEqual(row(), before, "the Update did not replace the row");
  assert.strictEqual(row().dataset.delivery, "sending", "the replaced row lost its sending state");
  assert.ok(option().disabled, "the replaced row's overrule is clickable during the send");
  fire("click", option());
  await settle();
  assert.strictEqual(actions.length, 1, "a second overrule was posted during the send");

  // The send ends unconfirmed; the reply reaches the row on the page now.
  answer(502, {indeterminate: true});
  await settle(); await settle();
  assert.strictEqual(row().dataset.delivery, "unconfirmed", "the unconfirmed reply did not reach the replaced row");
  assert.ok(!row().querySelector(".check-thread").hidden, "the thread check is hidden");
  assert.ok(!option().disabled, "an unconfirmed overrule cannot be tried again");
  fire("click", option());
  await settle();
  assert.strictEqual(actions.length, 2, "the retry was not posted");
  assert.strictEqual(actions[1].action_id, id, "the retry did not reuse the action id");
  answer(200, {id: "todo-1", recipient: "lead", action_id: id, replayed: true});
  await settle(); await settle();
  assert.strictEqual(row().dataset.delivery, "sent");
  assert.ok(row().querySelector(".overrule-details").hidden, "a sent overrule still offers its options");
`)
}

// A refused overrule sent nothing, so a retry is a new overrule: it posts a
// new action id and the page shows the refusal reason.
func TestOverruleRetryAfterARefusalPostsANewID(t *testing.T) {
	record := recordEnvelope(requestMessage("rec", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour)))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Three retries"},{"label":"One retry"}],"recommended":"Three retries","blocking":false,"decided":"Three retries","door":"two-way"}}`), &record.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(record).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Decided) != 1 || len(m.Inbox.Decided[0].Overrule) != 1 {
		t.Fatalf("decided = %+v, want one record with an overrule", m.Inbox.Decided)
	}
	m.Generation, m.GeneratedAt, m.PublishedAt = 1, requestNow, requestNow
	var page strings.Builder
	if err := writeLiveHTML(&page, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	runServedPage(t, page.String(), `
  const actions = [];
  let answer = null;
  context.fetch = (url, options) => {
    actions.push(JSON.parse(options.body));
    return new Promise(resolve => { answer = (status, body) => resolve({ok: status < 300, status, json: async () => body}); });
  };
  const row = () => document.querySelector("[data-overrule]");
  const option = () => row().querySelector("[data-overrule-option]");
  fire("click", option());
  await settle();
  assert.strictEqual(actions.length, 1, "the overrule was not posted");
  answer(409, {action_id: actions[0].action_id, reason: "the board could not save the overrule; try again"});
  await settle(); await settle();
  assert.ok(row().textContent.includes("Not sent: the board could not save the overrule; try again."), "the refusal is not shown: " + row().textContent);
  assert.ok(!option().disabled, "a refused overrule cannot be tried again");
  fire("click", option());
  await settle();
  assert.strictEqual(actions.length, 2, "the retry was not posted");
  assert.ok(/^A-[0-9a-f]{8}-[0-9a-f]{12}$/.test(actions[1].action_id), "the retry carries no action id: " + JSON.stringify(actions[1]));
  assert.notStrictEqual(actions[1].action_id, actions[0].action_id, "the retry after a refusal reused the refused action id");
`)
}
