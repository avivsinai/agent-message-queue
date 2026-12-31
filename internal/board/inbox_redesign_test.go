package board

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestInboxTabsKeepServerFallbackAndRealRequestStates(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, Config: DefaultConfig(), labelKey: testLabelKey, Inbox: Inbox{
		Items: []OwnerItem{
			{ID: "decision", Kind: "decision", Title: "Pick a path", Options: []OwnerOption{{Label: "A"}}, Since: now.Add(-time.Hour)},
			{ID: "permission", Kind: "question", Title: "Allow a tool", ToolApproval: &InboxToolApproval{}, Since: now.Add(-2 * time.Hour)},
			{ID: "review", Kind: "review_request", Title: "Review the change", Since: now.Add(-3 * time.Hour)},
			{ID: "question", Kind: "question", Title: "Plain question", Since: now.Add(-4 * time.Hour)},
			{ID: "undated", Kind: "question", Title: "Undated question"},
		},
		Answered: []AnsweredItem{{ID: "answered", Title: "Answered question", Answer: "Use A", AnsweredAt: now.Add(-time.Hour)}},
		Mail:     []OwnerMail{{Session: "s1", Unread: 2, OldestAgeSeconds: 60}},
		OldMail:  &OwnerOldMail{Rows: []OwnerMail{{Session: "s2", Unread: 3, OldestAgeSeconds: 120}}},
	}}
	m.Inbox.OldMail.Unread = 3
	// The owner removed the Mail tab: unread mail counts stay in the machine
	// faces, and the page has no Mail chip, panel or read command.
	request := func(id string, assessed bool, replies []string) Request {
		request := inboxBetweenRequest(id, now.Add(-time.Hour))
		request.Recipients[0].Scoped = assessed
		request.Recipients[0].DirectReplies = replies
		return request
	}
	m.Requests.Recent = []Request{request("open", true, nil), request("replied", true, []string{"answer"}), request("unknown", false, nil)}
	// Review finding: PR #2767 review found that Undated agent requests disappeared from Between agents HTML.
	undated := request("undated-between", true, nil)
	undated.Message.Created = ""
	m.Requests.Undated = []Request{undated}
	page := buildInboxHTMLPage(m, "", map[string]bool{"teams": true, "work": true})
	if page.BetweenOpen != 2 || page.BetweenReplied != 1 || page.BetweenUnknown != 1 {
		t.Fatalf("tab counts = open %d, replied %d, unknown %d", page.BetweenOpen, page.BetweenReplied, page.BetweenUnknown)
	}
	counts := map[string]int{}
	for _, filter := range page.Filters {
		counts[filter.Kind] = filter.Count
	}
	for kind, want := range map[string]int{"all": 5, "decision": 1, "question": 2, "approval": 1, "review": 1} {
		if counts[kind] != want {
			t.Errorf("filter %s = %d, want %d", kind, counts[kind], want)
		}
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for _, want := range []string{
		`data-inbox-filter="all" aria-pressed="false">All 5</button>`,
		`data-inbox-tab="answered" aria-pressed="false">Answered</button>`, `data-inbox-tab="between" aria-pressed="false">Between agents · 2 open</button>`,
		`data-inbox-panel="waiting"`, `data-inbox-panel="answered"`, `data-inbox-panel="between"`,
		`data-inbox-kind="decision"`, `data-inbox-kind="approval"`, `data-inbox-kind="review"`, `data-inbox-kind="question"`,
		"No reply yet", "Reply observed", "Replies not assessed", "subject undated-between", "time unknown", "amq thread",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Inbox lacks %q", want)
		}
	}
	// A live update keeps the typed Inbox search. The page saves and restores
	// only the shared search box, so the Inbox uses it.
	if !strings.Contains(html, `<input type="search" class="search view-search" id="inbox-search"`) {
		t.Error("the Inbox search box is not the shared search box")
	}
	for _, gone := range []string{`data-inbox-tab="mail"`, `data-inbox-panel="mail"`, `id="inbox/mail"`, "Mail for you", "Copy read command", "older unread", "obligation age"} {
		if strings.Contains(html, gone) {
			t.Errorf("the removed Mail tab remains at %q", gone)
		}
	}
	for _, panel := range []string{"waiting", "answered", "between"} {
		if strings.Contains(html, `data-inbox-panel="`+panel+`" hidden`) {
			t.Errorf("server hid the %s panel without JavaScript", panel)
		}
	}
	if strings.Contains(html, "amq thread") && strings.Contains(html, "--team") {
		t.Fatal("Between agents uses an invented --team flag")
	}
}

// Review finding: every filter count uses the same full item set as All.
func TestInboxFilterCountsCoverItemsBeyondTheRowLimit(t *testing.T) {
	m := Model{GeneratedAt: requestNow, Config: DefaultConfig()}
	for i := 0; i < viewLimit; i++ {
		m.Inbox.Items = append(m.Inbox.Items, OwnerItem{ID: "question-" + strconv.Itoa(i), Kind: "question", Since: requestNow})
	}
	m.Inbox.Items = append(m.Inbox.Items, OwnerItem{ID: "review", Kind: "review_request", Since: requestNow})
	page := buildInboxHTMLPage(m, "", nil)
	if len(page.Items) != viewLimit+1 || page.Count != viewLimit+1 {
		t.Fatalf("rendered rows = %d, Waiting = %d", len(page.Items), page.Count)
	}
	if page.More != "1 more item not shown here. Choose a kind or a team above to see them." {
		t.Fatalf("default view overflow line = %q", page.More)
	}
	// Review finding: a counted kind beyond the default limit appears under its filter.
	if !page.Items[viewLimit].BeyondLimit || page.Items[viewLimit].FilterKind != "review" {
		t.Fatalf("overflow row = %+v", page.Items[viewLimit])
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `data-inbox-beyond-limit="true" hidden`) {
		t.Fatal("overflow row is not hidden in the default document")
	}
	total := 0
	for _, filter := range page.Filters {
		if filter.Kind == "review" && filter.Count != 1 {
			t.Errorf("omitted review count = %d, want 1", filter.Count)
		}
		if filter.Kind != "all" {
			total += filter.Count
		}
	}
	if total != page.Count {
		t.Fatalf("kind counts = %d, All = %d", total, page.Count)
	}
}

// Review finding: filter chips use the kinds emitted by the Inbox projection.
func TestInboxFiltersUseProductionItemKinds(t *testing.T) {
	kinds := []string{"question", "todo", "review_request"}
	var messages []Message
	for _, kind := range kinds {
		messages = append(messages, requestMessage(kind, kind, "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow))
	}
	m := requestSnapshot(messages...).Project(DefaultConfig(), requestNow, "test")
	page := buildInboxHTMLPage(m, "", nil)
	got := map[string]string{}
	for _, item := range page.Items {
		got[item.Title] = item.FilterKind
	}
	for kind, want := range map[string]string{"question": "question", "todo": "question", "review_request": "review"} {
		if got["subject "+kind] != want {
			t.Errorf("production %s filter = %q, want %q (all rows: %+v)", kind, got["subject "+kind], want, page.Items)
		}
	}
	for kind, want := range map[string]string{"decision": "decision", "task": "task", "bead": "task", "tool_approval": "approval", "permission": "permission", "prompt": "permission"} {
		if got := ownerItemFilterKind(OwnerItem{Kind: kind}); got != want {
			t.Errorf("%s filter = %q, want %q", kind, got, want)
		}
	}
}

// The Inbox shows the open items of one AMQ team. The page has one chip row, so a team shows as one removable chip with its full
// count only while ?team= names it; the server renders every team chip
// hidden and the page script shows the one that matches.
// The base root is not a team. It is AMQ bookkeeping: its cards carry no team, it gets no chip, and the Inbox never names it.
// A team link (?team=) for an open team with nothing waiting finds its chip
// and does not show every team's cards.
func TestInboxTeamFiltersUseAMQTeamRecordsAndSessions(t *testing.T) {
	messages := []Message{
		requestMessage("collab-question", "question", "p2p/requester__user", "requester", []string{reservedHuman}, "collab", requestNow.Add(-time.Hour)),
		requestMessage("collab-review", "review_request", "p2p/requester__user", "requester", []string{reservedHuman}, "collab", requestNow.Add(-2*time.Hour)),
		requestMessage("api-question", "question", "p2p/requester__user", "requester", []string{reservedHuman}, "demo-api", requestNow.Add(-3*time.Hour)),
		requestMessage("api-question-2", "question", "p2p/requester__user", "requester", []string{reservedHuman}, "demo-api", requestNow.Add(-5*time.Hour)),
		requestMessage("api-question-3", "question", "p2p/requester__user", "requester", []string{reservedHuman}, "demo-api", requestNow.Add(-6*time.Hour)),
		requestMessage("base-question", "question", "p2p/requester__user", "requester", []string{reservedHuman}, "", requestNow.Add(-4*time.Hour)),
	}
	state := requestSnapshot(messages...)
	state.BaseRoot = t.TempDir()
	writeTeamRecordAt(t, state.BaseRoot, "collab", "", "2026-12-01T09:00:00Z")
	writeTeamRecordAt(t, state.BaseRoot, "quiet", "", "2026-12-01T09:00:00Z")
	writeTeamRecordAt(t, state.BaseRoot, "alpha", "", "2026-12-01T09:00:00Z")
	model := state.Project(DefaultConfig(), requestNow, "test")
	// The Teams view's prepare step, as the served page runs it.
	state.fillTeam(&model)
	var out strings.Builder
	if err := WriteHTML(&out, model, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for _, want := range []string{
		`data-inbox-filter="all" aria-pressed="false">All 6</button>`,
		// Two or more teams: the team chips are a row of their own.
		`<div class="chips inbox-teams" role="group" aria-label="Team"><button type="button" class="chip" data-inbox-team-filter data-inbox-team-all aria-pressed="true">All teams</button>`,
		`data-inbox-team-filter data-inbox-team="collab" aria-pressed="false">collab 2</button>`,
		`data-inbox-team-filter data-inbox-team="demo-api" aria-pressed="false">demo-api 3</button>`,
		`data-inbox-team-filter data-inbox-team="quiet" aria-pressed="false">quiet 0</button>`,
		`data-inbox-kind="question" data-inbox-team="collab"`,
		`data-inbox-kind="question" id="`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Inbox lacks %q", want)
		}
	}
	// A kind with nothing waiting has no chip, so the chip row stays short.
	if strings.Contains(html, `data-inbox-filter="decision"`) || !strings.Contains(html, `data-inbox-filter="review"`) {
		t.Error("the kind chips do not follow what waits")
	}
	inbox := html[strings.Index(html, `id="inbox"`):strings.Index(html, `data-inbox-panel="answered"`)]
	for _, unwanted := range []string{`data-inbox-team=""`, "base root"} {
		if strings.Contains(inbox, unwanted) {
			t.Errorf("Inbox names the base root as a team: %q", unwanted)
		}
	}
	// The team chips were sorted by name, so a team with more waiting items
	// could come after teams with fewer. The most waiting items come first,
	// even when the name sorts later, and equal counts keep name order.
	last := -1
	for _, team := range []string{"demo-api", "collab", "alpha", "quiet"} {
		at := strings.Index(html, `data-inbox-team="`+team+`" aria-pressed`)
		if at <= last {
			t.Errorf("the %s chip is out of order: the chips are not sorted by waiting count, then name", team)
		}
		last = at
	}
}

// A plain message counts on its own team's chip, and team chips with the
// same count stay in label order. Here the open team zeta gets its chip
// first, a question from alpha adds the second, and beta has only a plain
// message: zeta's message counts on zeta, and beta's chip sorts between
// alpha and zeta.
func TestInboxTeamChipsCountPlainMessagesOnTheirOwnTeam(t *testing.T) {
	state := requestSnapshot(
		requestMessage("alpha-question", "question", "p2p/requester__user", "requester", []string{reservedHuman}, "alpha", requestNow.Add(-3*time.Hour)),
		requestMessage("zeta-update", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "zeta", requestNow.Add(-2*time.Hour)),
		requestMessage("beta-update", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "beta", requestNow.Add(-time.Hour)),
	)
	state.BaseRoot = t.TempDir()
	writeTeamRecordAt(t, state.BaseRoot, "zeta", "", "2026-12-01T09:00:00Z")
	state.Input.Results[0].Result.AMQ.Gates = []Gate{
		{Session: "zeta", OpenCount: 1, OldestAgeSeconds: (2 * time.Hour).Seconds()},
		{Session: "beta", OpenCount: 1, OldestAgeSeconds: time.Hour.Seconds()},
	}
	model := state.Project(DefaultConfig(), requestNow, "test")
	state.fillTeam(&model)
	var out strings.Builder
	if err := WriteHTML(&out, model, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	last := -1
	for _, team := range []string{"alpha", "beta", "zeta"} {
		chip := `data-inbox-team-filter data-inbox-team="` + team + `" aria-pressed="false">` + team + ` 1</button>`
		at := strings.Index(html, chip)
		if at < 0 {
			t.Errorf("Inbox lacks %q", chip)
			continue
		}
		if at < last {
			t.Errorf("the %s chip is out of label order", team)
		}
		last = at
	}
}

func TestInboxTeamFilterCountsCoverItemsBeyondTheRowLimit(t *testing.T) {
	var messages []Message
	for i := 0; i < viewLimit+1; i++ {
		id := "collab-" + strconv.Itoa(i)
		messages = append(messages, requestMessage(id, "question", "p2p/requester__user", "requester", []string{reservedHuman}, "collab", requestNow.Add(-time.Duration(i)*time.Minute)))
	}
	messages = append(messages, requestMessage("api-review", "review_request", "p2p/requester__user", "requester", []string{reservedHuman}, "demo-api", requestNow))
	model := requestSnapshot(messages...).Project(DefaultConfig(), requestNow.Add(time.Hour), "test")
	var out strings.Builder
	if err := WriteHTML(&out, model, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for _, want := range []string{
		`data-inbox-team="collab" aria-pressed="false">collab 26</button>`,
		`data-inbox-team="demo-api" aria-pressed="false">demo-api 1</button>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Inbox lacks full team count %q", want)
		}
	}
}

// The Inbox sections are chips at the end of the chip row. The route picks the panel and presses its chip, a kind chip is on only on the
// Waiting panel, a panel chip moves the route, and a kind chip brings the
// owner back to Waiting.
// Kind, team and search text narrow the waiting cards
// together. The address keeps ?kind= and ?team=, the team row presses the
// chosen team, pressing it again shows every team, an unknown team shows
// every team, and search shows matches beyond the default limit.
// A live update keeps the typed Inbox search, and the search narrows the
// cards. The box is the shared search box: the shared filter reads
// it, and a card's text is read once, only for cards the chips let through.
func TestInboxRoutesAndFiltersOnThePage(t *testing.T) {
	messages := []Message{
		requestMessage("collab-review", "review_request", "p2p/requester__user", "requester", []string{reservedHuman}, "collab", requestNow.Add(-3*time.Hour)),
		requestMessage("api-question", "question", "p2p/requester__user", "requester", []string{reservedHuman}, "demo-api", requestNow.Add(-3*time.Hour+time.Minute)),
		requestMessage("base-question", "question", "p2p/requester__user", "requester", []string{reservedHuman}, "", requestNow.Add(-3*time.Hour+2*time.Minute)),
	}
	// The Inbox shows the longest waiting first: the newest questions fall
	// beyond the row limit.
	for i := 0; i < viewLimit; i++ {
		id := fmt.Sprintf("collab-q-%02d", i)
		messages = append(messages, requestMessage(id, "question", "p2p/requester__user", "requester", []string{reservedHuman}, "collab", requestNow.Add(-time.Duration(i+1)*time.Minute)))
	}
	state := requestSnapshot(messages...)
	state.BaseRoot = t.TempDir()
	writeTeamRecordAt(t, state.BaseRoot, "collab", "", "2026-12-01T09:00:00Z")
	writeTeamRecordAt(t, state.BaseRoot, "quiet", "", "2026-12-01T09:00:00Z")
	model := state.Project(DefaultConfig(), requestNow, "test")
	state.fillTeam(&model)
	var out strings.Builder
	if err := WriteHTML(&out, model, ""); err != nil {
		t.Fatal(err)
	}
	runServedPage(t, out.String(), `
  const view = document.getElementById("inbox");
  const list = view.querySelector("[data-inbox-current]").querySelectorAll("[data-inbox-kind]");
  const card = id => list.find(c => c.textContent.includes("subject " + id));
  const named = ["collab-review", "api-question", "base-question", "collab-q-24"];
  const visible = () => named.map(id => card(id).hidden ? 0 : 1).join("");
  const panels = view.querySelectorAll("[data-inbox-panel]");
  const shownPanel = () => panels.filter(p => !p.hidden).map(p => p.dataset.inboxPanel).join();
  const tab = panel => view.querySelectorAll("[data-inbox-tab]").find(c => c.dataset.inboxTab === panel);
  const tabPressed = () => view.querySelectorAll("[data-inbox-tab]").filter(c => c.getAttribute("aria-pressed") === "true").map(c => c.dataset.inboxTab).join();
  const kindChip = kind => view.querySelectorAll("[data-inbox-filter]").find(c => c.dataset.inboxFilter === kind);
  const teamChip = team => view.querySelectorAll("[data-inbox-team-filter]").find(c => c.dataset.inboxTeam === team);
  const pressed = () => view.querySelectorAll("[data-inbox-filter]").filter(c => c.getAttribute("aria-pressed") === "true").map(c => c.dataset.inboxFilter).join();
  const chips = () => view.querySelectorAll("[data-inbox-team-filter]").filter(c => c.getAttribute("aria-pressed") === "true").map(c => c.dataset.inboxTeam || "all").join();
  const search = view.querySelector(".view-search");
  const type = text => { search.value = text; fire("input", search); };
  const address = query => { window.location.search = query; go("#inbox"); };
  const empty = view.querySelector("[data-inbox-filter-empty]"), more = view.querySelector("[data-inbox-more]");
  const late = list.filter(c => c.dataset.inboxBeyondLimit === "true");
  assert.ok(late.length > 0 && more, "no card is beyond the row limit");
  // Count how often the filter reads a card's text.
  list.forEach(c => { c.reads = 0; const all = c.querySelectorAll; c.querySelectorAll = function (s) { if (s.includes(".question-title")) this.reads++; return all.call(this, s); }; });

  assert.strictEqual(shownPanel(), "waiting");
  assert.strictEqual(pressed(), "all");
  go("#inbox/answered");
  assert.strictEqual(pressed(), "", "a kind chip is on outside Waiting");
  // The owner removed the Mail tab: an old #inbox/mail link opens Waiting.
  go("#inbox/mail");
  assert.strictEqual(shownPanel(), "waiting", "the old mail route did not open Waiting");
  assert.strictEqual(tabPressed(), "", "the old mail route pressed a panel chip");
  assert.strictEqual(pressed(), "all", "the old mail route did not show every waiting card");
  [["#inbox", "waiting"], ["#inbox/answered", "answered"], ["#inbox/between", "between"]].forEach(function ([hash, panel]) {
    go(hash);
    assert.strictEqual(shownPanel(), panel, "wrong panel for " + hash);
    assert.strictEqual(tabPressed(), panel === "waiting" ? "" : panel, "wrong chip for " + hash);
  });
  fire("click", tab("answered"));
  assert.strictEqual(window.location.hash, "#inbox/answered", "a panel chip did not move the route");
  fire("click", kindChip("review"));
  assert.strictEqual(window.location.hash, "#inbox", "a kind chip did not return to Waiting");
  assert.strictEqual(shownPanel(), "waiting", "a kind chip did not show Waiting");
  assert.strictEqual(new URLSearchParams(window.location.search).get("kind"), "review", "the kind is not in the address");
  assert.strictEqual(visible(), "1000", "the review chip did not select its cards");
  assert.strictEqual(pressed(), "review", "only the chosen kind chip is on");
  assert.ok(empty.hidden, "a match showed the empty line");
  address("?kind=instruction");
  assert.strictEqual(pressed(), "all", "an unknown kind did not fall back to All");

  address("?token=keep&kind=question&team=collab");
  assert.strictEqual(visible(), "0001", "the address did not restore the kind and team");
  assert.strictEqual(pressed(), "question", "the kind chip is not on");
  assert.strictEqual(chips(), "collab", "the address did not press its team chip");
  assert.ok(empty.hidden && more.hidden, "empty line or More line is wrong");
  fire("click", teamChip("demo-api"));
  assert.strictEqual(visible(), "0100", "a team chip did not narrow to its team and keep the kind");
  assert.strictEqual(chips(), "demo-api", "the pressed team chip is wrong");
  assert.strictEqual(new URLSearchParams(window.location.search).get("team"), "demo-api", "the team is not in the address");
  fire("click", teamChip("demo-api"));
  assert.strictEqual(visible(), "0111", "pressing the chosen team again did not keep the kind");
  assert.strictEqual(chips(), "all", "pressing the chosen team again did not press All teams");
  const params = new URLSearchParams(window.location.search);
  assert.ok(params.get("token") === "keep" && params.get("kind") === "question" && !params.has("team"), "clearing the team lost the address: " + window.location.search);
  address("?team=collab");
  fire("click", teamChip(undefined));
  assert.strictEqual(chips(), "all", "All teams did not show every team");
  address("?team=no-such-team");
  assert.strictEqual(visible(), "1111", "an unknown team hid cards");
  assert.strictEqual(chips(), "all", "an unknown team pressed a team chip");
  address("?team=");
  assert.strictEqual(visible(), "1111", "an empty team selected the cards without a team");
  address("?team=quiet");
  assert.strictEqual(chips(), "quiet", "a team with nothing waiting showed no chip");
  assert.ok(!empty.hidden, "a team with nothing waiting did not say so");
  address("?token=keep");
  assert.strictEqual(visible(), "1111", "All did not show every card");
  assert.ok(late.every(c => c.hidden) && !more.hidden, "All did not keep the row limit and its More line");
  assert.ok(list.every(c => c.reads === 0), "a card's text was read with no search");
  // Review finding: an addressed card beyond the row limit stayed hidden (PR 3205 review).
  let addressedScrolls = 0;
  late[0].scrollIntoView = function () { addressedScrolls++; };
  go("#" + late[0].id);
  assert.ok(!late[0].hidden, "the addressed card stayed beyond the row limit");
  assert.ok(addressedScrolls > 0, "the addressed card did not scroll into view");
  assert.ok(late.slice(1).every(c => c.hidden), "an address showed unrelated cards beyond the row limit");
  go("#inbox");
  assert.ok(late.every(c => c.hidden), "leaving the card address kept later cards visible");

  address("?kind=review");
  type("collab-review");
  assert.strictEqual(visible(), "1000", "search and kind did not narrow together");
  assert.deepStrictEqual(list.filter(c => c.reads).map(c => c.dataset.inboxKind), ["review"], "search read cards the kind chip hides");
  address("?token=keep");
  const word = late[0].textContent.match(/subject (\S+)/)[1];
  type("  " + word.toUpperCase() + " ");
  assert.ok(!late[0].hidden && visible() === "0000", "search did not match a card beyond the row limit");
  assert.ok(more.hidden && empty.hidden, "search left the More line or showed the empty line");
  type("collab");
  assert.ok(list.every(c => c.reads === 1), "a card's text was read more than once");
  type("nothing matches");
  assert.ok(!empty.hidden, "a search with no match did not say so");
  window.location.search = "?kind=review&team=collab";
  fire("click", view.querySelector("[data-inbox-filter-reset]"));
  assert.strictEqual(search.value, "", "Show all kept the search text");
  assert.strictEqual(window.location.search, "", "Show all kept a filter in the address");
  assert.strictEqual(visible(), "1111", "Show all did not show every card");
`)
}

// Review finding: a linked late card did not update the more-items count (PR 3205 review).
func TestInboxLinkedCardUpdatesMoreCount(t *testing.T) {
	const suffix = " not shown here. Choose a kind or a team above to see them."
	for _, tc := range []struct {
		total       int
		linkedIndex int
		wantText    string
		wantHidden  bool
	}{
		{total: 27, linkedIndex: 26, wantText: "1 more item" + suffix},
		{total: 28, linkedIndex: 26, wantText: "2 more items" + suffix},
		{total: 26, linkedIndex: 25, wantHidden: true},
	} {
		t.Run(fmt.Sprintf("%d_requests", tc.total), func(t *testing.T) {
			var messages []Message
			for i := range tc.total {
				id := fmt.Sprintf("request-%02d", i)
				messages = append(messages, requestMessage(id, "question", "p2p/requester__user", "requester", []string{reservedHuman}, "", requestNow.Add(time.Duration(i)*time.Minute)))
			}
			model := requestSnapshot(messages...).Project(DefaultConfig(), requestNow.Add(time.Hour), "test")
			if len(model.Inbox.Items) != tc.total {
				t.Fatalf("Inbox items = %d, want %d", len(model.Inbox.Items), tc.total)
			}
			live := &Live{
				Load:  func() (FileConfig, []string) { return DefaultFileConfig(), nil },
				Build: func(context.Context, FileConfig) Model { return model },
				Now:   func() time.Time { return requestNow.Add(time.Hour) },
				Logf:  func(string, ...any) {},
				Ctx:   t.Context(),
			}
			live.ReadRequests()
			if !live.Refresh(t.Context()) {
				t.Fatal("initial refresh did not run")
			}
			response := httptest.NewRecorder()
			live.Handler("read-token", "localhost:1234").ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://localhost:1234/read-token/", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("served page HTTP %d", response.Code)
			}
			serverText := pluralize(tc.total-viewLimit, "more item") + suffix
			scenario := fmt.Sprintf(`
  const view = document.getElementById("inbox");
  const list = Array.from(view.querySelector("[data-inbox-current]").querySelectorAll("[data-inbox-kind]"));
  const more = view.querySelector("[data-inbox-more]");
  go("#" + list[%d].id);
  assert.strictEqual(list.filter(c => !c.hidden).length, 26);
  assert.strictEqual(more.hidden, %t);
`, tc.linkedIndex, tc.wantHidden)
			if !tc.wantHidden {
				scenario += fmt.Sprintf("  assert.strictEqual(more.textContent, %q);\n", tc.wantText)
			}
			scenario += fmt.Sprintf(`
  go("#inbox");
  assert.strictEqual(more.hidden, false);
  assert.strictEqual(more.textContent, %q);
`, serverText)
			runServedPage(t, response.Body.String(), scenario)
		})
	}
}

// Review finding: a linked owner message lowered the request-only overflow count.
func TestInboxLateMessageDoesNotChangeRequestCount(t *testing.T) {
	var messages []Message
	for i := range viewLimit + 2 {
		id := fmt.Sprintf("request-%02d", i)
		messages = append(messages, requestMessage(id, "question", "p2p/requester__user", "requester", []string{reservedHuman}, "", requestNow.Add(time.Duration(i)*time.Minute)))
	}
	model := requestSnapshot(messages...).Project(DefaultConfig(), requestNow.Add(time.Hour), "test")
	for i := range viewLimit + 2 {
		id := fmt.Sprintf("message-%02d", i)
		model.Inbox.messages = append(model.Inbox.messages, OwnerMessage{Key: id, Subject: "subject " + id, From: "lead", Since: requestNow})
	}
	live := &Live{
		Load:  func() (FileConfig, []string) { return DefaultFileConfig(), nil },
		Build: func(context.Context, FileConfig) Model { return model },
		Now:   func() time.Time { return requestNow.Add(time.Hour) },
		Logf:  func(string, ...any) {},
		Ctx:   t.Context(),
	}
	live.ReadRequests()
	if !live.Refresh(t.Context()) {
		t.Fatal("initial refresh did not run")
	}
	response := httptest.NewRecorder()
	live.Handler("read-token", "localhost:1234").ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://localhost:1234/read-token/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("served page HTTP %d", response.Code)
	}
	runServedPage(t, response.Body.String(), `
  const view = document.getElementById("inbox");
  const list = Array.from(view.querySelector("[data-inbox-current]").querySelectorAll("[data-inbox-kind]"));
  const more = view.querySelector("[data-inbox-more]");
  const lateMessage = list.find(c => c.dataset.inboxKind === "message" && c.dataset.inboxBeyondLimit === "true");
  assert.ok(lateMessage);
  go("#" + lateMessage.id);
  assert.ok(!lateMessage.hidden);
  assert.strictEqual(more.textContent, "2 more items not shown here. Choose a kind or a team above to see them.");
`)
}

// No page shows a byte count such as "Free text is limited to 64 KiB (65536
// bytes)"; the server still enforces the limit.
func TestInboxShowsNoByteCount(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	ask.Body = "The login page fails on Safari. Which scope?"
	m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("Inbox items = %d, want 1", len(m.Inbox.Items))
	}
	var out strings.Builder
	if err := writeLiveHTML(&out, m, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	section := viewHTML(t, out.String(), `<section class="view view-inbox"`)
	if !strings.Contains(section, "Answer in your own words") {
		t.Fatal("the answerable card has no free-text answer")
	}
	if byteCount := regexp.MustCompile(`(?i)\b\d[\d,.]*\s*(bytes?|KiB|MiB|KB|MB)\b`).FindString(section); byteCount != "" {
		t.Errorf("the Inbox shows a byte count: %q", byteCount)
	}
}

// Card labels are sentence case; For and Against are
// bold 12px heads, as the reference's h3.
func TestInboxCardLabelsAreSentenceCase(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, Config: DefaultConfig(), labelKey: testLabelKey, Inbox: Inbox{Items: []OwnerItem{
		{ID: "question", Kind: "question", Title: "Plain question", Since: now.Add(-time.Hour)},
		{ID: "review", Kind: "review_request", Title: "Review the change", Since: now.Add(-time.Hour)},
		{ID: "gate", Kind: "question", Title: "Allow a tool", ToolApproval: &InboxToolApproval{}, toolApprovalID: "gate-1", Since: now.Add(-time.Hour)},
		{ID: "bead", Kind: "bead", Bead: "am-12", Title: "Close the bead", Since: now.Add(-time.Hour)},
		{ID: "unknown", Title: "No kind", Since: now.Add(-time.Hour)},
	}}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	section := viewHTML(t, out.String(), `<section class="view view-inbox"`)
	for _, want := range []string{"Review request", "Tool approval", "Bead am-12"} {
		if !strings.Contains(section, `<span class="item-kind">`+want+`</span>`) {
			t.Errorf("card label %q is missing", want)
		}
	}
	// A question has no kind word: its title asks.
	if strings.Contains(section, `<span class="item-kind">Question</span>`) {
		t.Error("a question says its kind")
	}
	for _, unwanted := range []string{">question<", ">review request<", ">tool approval<", ">bead am-12<"} {
		if strings.Contains(section, unwanted) {
			t.Errorf("a card label is lowercase: %q", unwanted)
		}
	}
	if !strings.Contains(assetText(t, "page.css"), ".pros-cons-head { display: block; margin: 0; font-size: 12px; font-weight: 700; }") {
		t.Error("For and Against are not bold")
	}
}

// Waiting is two lists, what blocks work and what can wait. One item is open,
// the first; every other item is a closed row that says who asks, for how
// long and what the answer takes. An age over a day reads as a wait.
func TestInboxWaitingIsTwoListsOfRowsWithOneOpenItem(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, Config: DefaultConfig(), labelKey: testLabelKey, Inbox: Inbox{Items: []OwnerItem{
		{ID: "slow", Kind: "question", Title: "The nightly run is slow", From: "search-lead in search", Since: now.Add(-5 * time.Hour), Blocking: true,
			Options: []OwnerOption{{Label: "Four machines"}, {Label: "Only changed pages"}}, Recommended: "Four machines"},
		{ID: "table", Kind: "question", Title: "Delete the old table?", From: "checkout-lead in checkout", Since: now.Add(-38 * time.Minute), Blocking: true, Door: DoorOneWay,
			Options: []OwnerOption{{Label: "Delete it now"}, {Label: "Keep it"}}},
		{ID: "guide", Kind: "question", Title: "Keep the printed guide?", From: "docs-lead in docs", Since: now.Add(-6 * 24 * time.Hour),
			Options: []OwnerOption{{Label: "Keep it"}, {Label: "Stop it"}, {Label: "Ask the readers"}}},
	}}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	section := viewHTML(t, out.String(), `<section class="view view-inbox"`)
	if !inOrder(section,
		`Blocks work <span class="inbox-group-count">2</span>`,
		`name="inbox-open" open>`, "The nightly run is slow", `<strong>search-lead</strong> in search`, `<span class="when-open">asked </span><time datetime="2026-12-19T07:00:00Z">5 h ago</time>`, `<span class="when-closed"> · recommends A, Four machines</span>`,
		`name="inbox-open">`, "Delete the old table?", `<span class="when-closed"> · Delete it now or Keep it</span>`, `<span class="flag item-door"><span class="mark mark-door" aria-hidden="true"></span>One-way door</span>`,
		`Can wait <span class="inbox-group-count">1</span>`,
		`name="inbox-open">`, "Keep the printed guide?", `<span class="item-wait"><time datetime="2026-12-13T12:00:00Z">waits 6 days</time></span>`, `<span class="when-closed"> · 3 options, no recommendation</span>`,
	) {
		t.Errorf("Waiting does not read as two lists of rows with the first item open: %s", section)
	}
	if open := strings.Count(section, `name="inbox-open" open>`); open != 1 {
		t.Errorf("open items = %d, want 1", open)
	}
}
