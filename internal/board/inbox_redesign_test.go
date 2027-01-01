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

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// The lead fact of the Inbox says how many items wait, then how many of them
// block work and how many are one-way doors. A part that is zero is left
// out. With nothing waiting it says how long ago the owner last answered,
// when the page holds an answer.
func TestInboxLeadFactCountsWhatWaits(t *testing.T) {
	for _, row := range []struct {
		items, blocking, doors int
		lastAnswer, want       string
	}{
		{8, 3, 2, "", "8 wait on you. 3 block work, and 2 are one-way doors."},
		{8, 1, 0, "", "8 wait on you. 1 blocks work."},
		{8, 0, 1, "2 h", "8 wait on you. 1 is a one-way door."},
		{5, 0, 0, "", "5 wait on you."},
		{1, 1, 1, "", "1 waits on you. It blocks work, and it is a one-way door."},
		{1, 0, 0, "", "1 waits on you."},
		{0, 0, 0, "2 h", "Nothing waits on you. Your last answer was 2 h ago."},
		{0, 0, 0, "", "Nothing waits on you."},
	} {
		lead, rest := inboxLead(row.items, row.blocking, row.doors, row.lastAnswer)
		if got := strings.TrimSpace(lead + " " + rest); got != row.want {
			t.Errorf("lead fact for %d items, %d blocking, %d doors = %q, want %q", row.items, row.blocking, row.doors, got, row.want)
		}
	}
}

// The now-line of the Inbox links one figure of Health and one of Usage.
// Each figure is the one its own page prints in the same render: the words
// of the Health menu entry, and the first plan reading of Usage. A page with
// no such figure has no now-line.
func TestInboxNowLineRepeatsTheFiguresOfHealthAndUsage(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	page := func(m Model) string {
		t.Helper()
		var out strings.Builder
		if err := WriteHTML(&out, m, ""); err != nil {
			t.Fatal(err)
		}
		return withoutEmbeddedAssets(out.String())
	}
	m := healthFixture(now)
	m.labelKey = testLabelKey
	used := 62.0
	m.Usage = &UsageView{Fleet: []Usage{{Window: usage.Window7d}}, Accounts: []AccountUsage{{Key: "claude:/home/.claude", Harness: usage.Claude, Limits: []usage.Limit{{
		Kind: "window", Name: "five_hour", Source: "claude-statusline", UsedPercent: &used, WindowMinutes: 300, AsOf: now.Add(-2 * time.Minute),
	}}}}}
	html := page(m)
	line := regexp.MustCompile(`<p class="now-line">(.*?)</p>`).FindStringSubmatch(html)
	if line == nil {
		t.Fatal("the Inbox has no now-line")
	}
	links := regexp.MustCompile(`<a href="#([a-z]+)">([^<]*)</a>`).FindAllStringSubmatch(line[1], -1)
	if len(links) != 2 || links[0][1] != "health" || links[1][1] != "usage" {
		t.Fatalf("now-line links = %q, want Health then Usage", links)
	}
	if words := links[0][2]; !strings.Contains(html, `aria-label="Health, `+words+`"`) {
		t.Errorf("the now-line says %q, and the Health menu entry does not", words)
	}
	account, left, found := strings.Cut(links[1][2], ": ")
	usagePage := viewHTML(t, html, `<section class="view view-cost"`)
	if !found || left != "38% left" || !strings.Contains(usagePage, `<div class="usage-limit-who">`+account) || !strings.Contains(usagePage, `aria-valuetext="38% left"`) {
		t.Errorf("the now-line says %q, and Usage does not lead with that reading", links[1][2])
	}
	if quiet := page(Model{Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now, labelKey: testLabelKey}); strings.Contains(quiet, "now-line") {
		t.Error("a page with no Health or Usage figure has a now-line")
	}
}

// The messages with one subject from one agent are one row of the Messages
// tab. The row says how many it holds, and each of them can be read in it.
// The tab counts every message.
func TestInboxMessagesWithOneSubjectFromOneAgentAreOneRow(t *testing.T) {
	now := requestNow
	first := requestMessage("build-1", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-3*time.Hour))
	second := requestMessage("build-2", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-2*time.Hour))
	other := requestMessage("build-3", "status", "p2p/user__worker", "worker", []string{reservedHuman}, "collab", now.Add(-time.Hour))
	first.Subject, second.Subject, other.Subject = "Build report", "Build report", "Build report"
	s := requestSnapshot(first, second, other)
	s.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "collab", OpenCount: 3, OldestAgeSeconds: (3 * time.Hour).Seconds()}}
	var out strings.Builder
	if err := WriteHTML(&out, s.Project(DefaultConfig(), now, "test"), ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	rows := regexp.MustCompile(`(?s)<article class="message-row".*?</article>`).FindAllString(html, -1)
	if len(rows) != 2 {
		t.Fatalf("message rows = %d, want one for each agent", len(rows))
	}
	// The newest message leads: the row of worker, then the two of lead.
	if !strings.Contains(rows[0], "<strong>worker") || strings.Contains(rows[0], "messages") || !strings.Contains(rows[0], "body build-3") {
		t.Errorf("the row of one message is wrong: %s", rows[0])
	}
	if !strings.Contains(rows[1], "<strong>lead") || !strings.Contains(rows[1], "· 2 messages") || !inOrder(rows[1], "body build-2", "body build-1") {
		t.Errorf("the row of two messages is wrong: %s", rows[1])
	}
	if !strings.Contains(html, `data-tab="inbox/mail">Messages<span class="tab-count">3</span></a>`) {
		t.Error("the Messages tab does not count every message")
	}
}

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
	// The unread mail counts stay in the machine faces: they are no message
	// of the page, and the page has no read command for them.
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
		`<a href="#inbox" data-tab="inbox-waiting" aria-current="page">Waiting<span class="tab-count">5</span></a>`,
		`<a href="#inbox/answered" data-tab="inbox/answered">Answered<span class="tab-count">1</span></a>`,
		`<a href="#inbox/between" data-tab="inbox/between">Between agents<span class="tab-count">2 open</span></a>`,
		`<a href="#inbox/mail" data-tab="inbox/mail">Messages</a>`,
		`data-inbox-panel="waiting" id="inbox-waiting" data-tab-panel`, `data-inbox-panel="answered" id="inbox/answered" data-tab-panel`,
		`data-inbox-panel="between" id="inbox/between" data-tab-panel`, `data-inbox-panel="mail" id="inbox/mail" data-tab-panel`,
		`<b>5 wait on you.</b>`, "No unread message.",
		`data-inbox-kind="decision"`, `data-inbox-kind="approval"`, `data-inbox-kind="review"`, `data-inbox-kind="question"`,
		"No reply yet", "Reply observed", "Replies not assessed", "subject undated-between", "time unknown", "Ask the coordinator to read this thread to you.",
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
	// 5 items of one team need no filter: the page has no chip and no team select.
	for _, gone := range []string{`data-inbox-filter="`, "data-inbox-team-select", "Mail for you", "Copy read command", "older unread", "obligation age"} {
		if strings.Contains(html, gone) {
			t.Errorf("the page shows %q", gone)
		}
	}
	assertNoCopyCommandSurface(t, viewHTML(t, html, `<section class="view view-inbox"`))
	for _, panel := range []string{"waiting", "answered", "between", "mail"} {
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
	if page.More != "1 more item" || !page.ShowFilters {
		t.Fatalf("default view overflow line = %q, filters on the page = %v", page.More, page.ShowFilters)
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
	// The line names only a control that the page shows: this Inbox has no team.
	if !strings.Contains(out.String(), "1 more item</span> not shown here. Choose a kind above to see them.") {
		t.Fatal("the overflow line does not name the kind chips alone")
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

// The Inbox shows the open items of one AMQ team. With more than one team the
// chip row ends with a team select: one option for each team, with its full
// count. The base root is not a team. It is AMQ bookkeeping: its items carry
// no team, it gets no option, and the Inbox never names it. A team link
// (?team=) for an open team with nothing waiting finds its option and does
// not show every team's items.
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
		// More than one team: the team select ends the chip row.
		`<select class="team-select" data-inbox-team-select aria-label="Team"><option value="">All teams</option>`,
		`<option value="collab">collab (2)</option>`,
		`<option value="demo-api">demo-api (3)</option>`,
		`<option value="quiet">quiet</option>`,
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
	// The teams were sorted by name, so a team with more waiting items
	// could come after teams with fewer. The most waiting items come first,
	// even when the name sorts later, and equal counts keep name order.
	last := -1
	for _, team := range []string{"demo-api", "collab", "alpha", "quiet"} {
		at := strings.Index(html, `<option value="`+team+`">`)
		if at <= last {
			t.Errorf("the %s option is out of order: the teams are not sorted by waiting count, then name", team)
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
		`<option value="collab">collab (26)</option>`,
		`<option value="demo-api">demo-api (1)</option>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Inbox lacks full team count %q", want)
		}
	}
}

// The parts of the Inbox are tabs. The address picks the part and marks its
// tab current; #inbox/mail opens Messages.
// Kind, team and search text narrow the waiting cards
// together. The address keeps ?kind= and ?team=, the team select shows the
// chosen team, All teams shows every team, an unknown team shows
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
	// Seven answers: the oldest two are behind "Show 2 more". Two requests
	// between agents are rows of their own tab.
	answered := func(n int) []Message {
		var pairs []Message
		for i := 0; i < n; i++ {
			// One thread for each pair: an answered row opens on its whole thread.
			ask, answer, agent := fmt.Sprintf("ask-%02d", i), fmt.Sprintf("answer-%02d", i), fmt.Sprintf("lead%02d", i)
			pairs = append(pairs,
				requestMessage(ask, "question", "p2p/"+agent+"__user", agent, []string{reservedHuman}, "collab", requestNow.Add(-2*time.Hour)),
				requestMessage(answer, "answer", "p2p/"+agent+"__user", reservedHuman, []string{agent}, "collab", requestNow.Add(-time.Duration(i+1)*time.Minute), ask))
		}
		return pairs
	}
	messages = append(messages, answered(answeredViewLimit+2)...)
	messages = append(messages,
		requestMessage("peer-review", "review_request", "p2p/builder__reviewer", "builder", []string{"reviewer"}, "collab", requestNow.Add(-time.Hour)),
		requestMessage("peer-question", "question", "p2p/builder__reviewer", "reviewer", []string{"builder"}, "collab", requestNow.Add(-30*time.Minute)))
	state := requestSnapshot(messages...)
	state.BaseRoot = t.TempDir()
	writeTeamRecordAt(t, state.BaseRoot, "collab", "", "2026-12-01T09:00:00Z")
	writeTeamRecordAt(t, state.BaseRoot, "quiet", "", "2026-12-01T09:00:00Z")
	model := state.Project(DefaultConfig(), requestNow, "test")
	state.fillTeam(&model)
	// One decision of an agent is a row of Answered too.
	model.Inbox.Decided = append(model.Inbox.Decided, DecidedRecord{ID: "decided-one", Title: "subject decided-one", From: "lead00", Decided: "Keep", Since: requestNow.Add(-time.Hour)})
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
  const currentTab = () => view.querySelectorAll("[data-tab]").filter(c => c.getAttribute("aria-current") === "page").map(c => c.getAttribute("href")).join();
  const kindChip = kind => view.querySelectorAll("[data-inbox-filter]").find(c => c.dataset.inboxFilter === kind);
  const teamSelect = view.querySelector("[data-inbox-team-select]");
  const chooseTeam = team => { teamSelect.value = team; fire("change", teamSelect); };
  const pressed = () => view.querySelectorAll("[data-inbox-filter]").filter(c => c.getAttribute("aria-pressed") === "true").map(c => c.dataset.inboxFilter).join();
  const chips = () => teamSelect.value || "all";
  const search = view.querySelector(".view-search");
  const type = text => { search.value = text; fire("input", search); };
  const address = query => { window.location.search = query; go("#inbox"); };
  const empty = view.querySelector("[data-inbox-filter-empty]"), more = view.querySelector("[data-inbox-more]");
  const late = list.filter(c => c.dataset.inboxBeyondLimit === "true");
  assert.ok(late.length > 0 && more, "no card is beyond the row limit");
  assert.ok(more.textContent.includes("Choose a kind or a team above"), "the More line does not name the two filters of this page: " + more.textContent);
  // Count how often the filter reads a card's text.
  list.forEach(c => { c.reads = 0; const all = c.querySelectorAll; c.querySelectorAll = function (s) { if (s.includes(".question-title")) this.reads++; return all.call(this, s); }; });

  assert.strictEqual(shownPanel(), "waiting");
  assert.strictEqual(pressed(), "all");
  // Each tab is a link: its address shows its part and marks it current.
  // #inbox/mail opens Messages.
  [["#inbox/answered", "answered"], ["#inbox/between", "between"], ["#inbox/mail", "mail"], ["#inbox", "waiting"]].forEach(function ([hash, panel]) {
    go(hash);
    assert.strictEqual(shownPanel(), panel, "wrong panel for " + hash);
    assert.strictEqual(currentTab(), hash, "wrong tab for " + hash);
  });
  fire("click", kindChip("review"));
  assert.strictEqual(window.location.hash, "#inbox", "a kind chip left Waiting");
  assert.strictEqual(shownPanel(), "waiting", "a kind chip did not keep Waiting");
  assert.strictEqual(new URLSearchParams(window.location.search).get("kind"), "review", "the kind is not in the address");
  assert.strictEqual(visible(), "1000", "the review chip did not select its cards");
  assert.strictEqual(pressed(), "review", "only the chosen kind chip is on");
  assert.ok(empty.hidden, "a match showed the empty line");
  address("?kind=instruction");
  assert.strictEqual(pressed(), "all", "an unknown kind did not fall back to All");

  address("?token=keep&kind=question&team=collab");
  assert.strictEqual(visible(), "0001", "the address did not restore the kind and team");
  assert.strictEqual(pressed(), "question", "the kind chip is not on");
  assert.strictEqual(chips(), "collab", "the address did not choose its team");
  assert.ok(empty.hidden && more.hidden, "empty line or More line is wrong");
  chooseTeam("demo-api");
  assert.strictEqual(visible(), "0100", "the team select did not narrow to its team and keep the kind");
  assert.strictEqual(new URLSearchParams(window.location.search).get("team"), "demo-api", "the team is not in the address");
  chooseTeam("");
  assert.strictEqual(visible(), "0111", "All teams did not keep the kind");
  const params = new URLSearchParams(window.location.search);
  assert.ok(params.get("token") === "keep" && params.get("kind") === "question" && !params.has("team"), "clearing the team lost the address: " + window.location.search);
  address("?team=no-such-team");
  assert.strictEqual(visible(), "1111", "an unknown team hid cards");
  assert.strictEqual(chips(), "all", "an unknown team chose a team");
  address("?team=");
  assert.strictEqual(visible(), "1111", "an empty team selected the cards without a team");
  address("?team=quiet");
  assert.strictEqual(chips(), "quiet", "a team with nothing waiting has no option");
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

  // Review finding: a search did nothing on Answered and Between agents (lead review of the four-tab Inbox).
  const part = name => view.querySelector('[data-inbox-panel="' + name + '"]');
  const subject = row => row.querySelector("h3").textContent.match(/subject (\S+)/)[1];
  const left = name => part(name).querySelectorAll(".decided-row, .answered-row, .between-row").filter(r => !r.hidden).map(subject).join();
  const none = name => part(name).querySelector("[data-inbox-search-empty]");
  const older = view.querySelector(".answered-more"), answers = view.querySelector("#inbox-answers").closest("section");
  go("#inbox/answered");
  assert.ok(!older.open, "Answered did not start with its older answers closed");
  type("ASK-06");
  assert.strictEqual(left("answered"), "ask-06", "the search did not narrow the answers");
  assert.ok(older.open && !older.hidden && none("answered").hidden, "an answer behind Show more matched and stayed closed");
  assert.strictEqual(answers.querySelector(".inbox-group-count").textContent, "1", "the count of the list is not the number of rows it shows");
  type("ask-00");
  assert.strictEqual(left("answered"), "ask-00", "the search did not move to an open answer");
  assert.ok(older.hidden && !older.open && !answers.hidden, "Show more stayed open with no match in it");
  type("decided-one");
  assert.strictEqual(left("answered"), "decided-one", "the search did not narrow to the decision");
  assert.ok(answers.hidden && none("answered").hidden, "a matching decision did not stand alone");
  type("ask-00");
  go("#inbox/between");
  type("peer-review");
  assert.strictEqual(left("between"), "peer-review", "the search did not narrow the requests between agents");
  assert.ok(none("between").hidden && !none("answered").hidden && answers.hidden, "the lines of the parts do not follow their rows");
  type("nothing matches");
  assert.ok(!none("between").hidden, "Between agents did not say that no request matches");
  fire("click", none("between").querySelector(".clear-search"));
  assert.strictEqual(left("between"), "peer-question,peer-review", "Show all did not show every request");
  assert.strictEqual(left("answered").split(",").length, 8, "Show all did not show the decision and every answer");
  assert.strictEqual(answers.querySelector(".inbox-group-count").textContent, "7", "Show all did not give the list its count again");
  assert.ok(none("between").hidden && none("answered").hidden && !older.open && !older.hidden && !answers.hidden, "Show all left a search state");
`)

	// With nothing waiting, Waiting shows the answers, and the search reads them.
	quiet := requestSnapshot(answered(2)...).Project(DefaultConfig(), requestNow, "test")
	if len(quiet.Inbox.Items) != 0 {
		t.Fatalf("the quiet Inbox has waiting items: %+v", quiet.Inbox.Items)
	}
	out.Reset()
	if err := WriteHTML(&out, quiet, ""); err != nil {
		t.Fatal(err)
	}
	runServedPage(t, out.String(), `
  const view = document.getElementById("inbox"), search = view.querySelector(".view-search");
  const type = text => { search.value = text; fire("input", search); };
  const lists = view.querySelector("[data-inbox-quiet]");
  const left = () => lists.querySelectorAll(".answered-row").filter(r => !r.hidden).length;
  assert.ok(!lists.hidden && left() === 2, "Waiting does not show the last answers");
  type("ask-01");
  assert.strictEqual(left(), 1, "the search did not narrow the answers under Waiting");
  type("nothing matches");
  assert.ok(left() === 0 && !lists.querySelector("[data-inbox-search-empty]").hidden, "the answers under Waiting did not say that none matches");
  assert.ok(view.querySelector("[data-inbox-filter-empty]").hidden, "Waiting spoke of an item with nothing waiting");
`)
}

// Review finding: a linked late card did not update the more-items count (PR 3205 review).
func TestInboxLinkedCardUpdatesMoreCount(t *testing.T) {
	const suffix = " not shown here. Choose a kind above to see them."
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
