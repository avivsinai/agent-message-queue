package board

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestInboxRoutesAndFallbacks(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "server fallback and request states", run: inboxTabsKeepServerFallbackAndRealRequestStates},
		{name: "tab script", run: inboxTabScriptRoutesAndFilters},
	} {
		t.Run(test.name, test.run)
	}
}

func TestInboxFilters(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "overflow counts", run: inboxFilterCountsCoverItemsBeyondTheRowLimit},
		{name: "overflow rows", run: inboxFilterRevealsEveryMatchingOverflowRow},
		{name: "production item kinds", run: inboxFiltersUseProductionItemKinds},
	} {
		t.Run(test.name, test.run)
	}
}

func inboxTabsKeepServerFallbackAndRealRequestStates(t *testing.T) {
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
	request := func(id string, assessed bool, replies []string) Request {
		request := inboxBetweenRequest(id, now.Add(-time.Hour))
		request.Recipients[0].Scoped = assessed
		request.Recipients[0].DirectReplies = replies
		return request
	}
	m.Requests.Recent = []Request{request("open", true, nil), request("replied", true, []string{"answer"}), request("unknown", false, nil)}
	page := buildInboxHTMLPage(m, "", map[string]bool{"teams": true, "work": true})
	if page.Oldest != "4 h" {
		t.Fatalf("oldest = %q, want the oldest dated item", page.Oldest)
	}
	if page.MailUnread != 5 || page.BetweenOpen != 1 || page.BetweenReplied != 1 || page.BetweenUnknown != 1 {
		t.Fatalf("tab counts = mail %d, open %d, replied %d, unknown %d", page.MailUnread, page.BetweenOpen, page.BetweenReplied, page.BetweenUnknown)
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
		`href="#inbox"`, `href="#inbox/mail"`, `href="#inbox/answered"`, `href="#inbox/between"`,
		`data-inbox-panel="waiting"`, `data-inbox-panel="mail"`, `data-inbox-panel="answered"`, `data-inbox-panel="between"`,
		`data-inbox-kind="decision"`, `data-inbox-kind="approval"`, `data-inbox-kind="review"`, `data-inbox-kind="question"`,
		"No reply yet", "Reply observed", "Replies not assessed", "amq thread", "5 new", "teams are open",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Inbox lacks %q", want)
		}
	}
	for _, panel := range []string{"waiting", "mail", "answered", "between"} {
		if strings.Contains(html, `data-inbox-panel="`+panel+`" hidden`) {
			t.Errorf("server hid the %s panel without JavaScript", panel)
		}
	}
	if strings.Contains(html, "amq thread") && strings.Contains(html, "--team") {
		t.Fatal("Between agents uses an invented --team flag")
	}
}

// Filter counts omitted kinds beyond the default row limit.
func inboxFilterCountsCoverItemsBeyondTheRowLimit(t *testing.T) {
	m := Model{GeneratedAt: requestNow, Config: DefaultConfig()}
	for i := 0; i < viewLimit; i++ {
		m.Inbox.Items = append(m.Inbox.Items, OwnerItem{ID: "question-" + strconv.Itoa(i), Kind: "question", Since: requestNow})
	}
	m.Inbox.Items = append(m.Inbox.Items, OwnerItem{ID: "review", Kind: "review_request", Since: requestNow})
	page := buildInboxHTMLPage(m, "", nil)
	if len(page.Items) != viewLimit+1 || page.Count != viewLimit+1 {
		t.Fatalf("rendered rows = %d, Waiting = %d", len(page.Items), page.Count)
	}
	if page.More == "" {
		t.Fatal("default view lost its overflow count")
	}
	// A counted overflow kind did not appear under its filter.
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

func inboxFilterRevealsEveryMatchingOverflowRow(t *testing.T) {
	block := pageScriptBlock(t, "  function applyInboxFilter", "  function syncInboxTabs")
	harness := `
const vm = require("vm");
function button(kind) { return {dataset:{inboxFilter:kind},attrs:{},setAttribute(k,v){this.attrs[k]=v;}}; }
const buttons=[button("all"),button("review")], empty={hidden:true}, more={hidden:false};
const rows=[{dataset:{inboxKind:"question"},hidden:false},{dataset:{inboxKind:"review",inboxBeyondLimit:"true"},hidden:true}];
const current={querySelectorAll(){return rows;}};
const view={querySelector(selector){if(selector==="[data-inbox-current]")return current;if(selector==="[data-inbox-filter-empty]")return empty;if(selector==="[data-inbox-more]")return more;return {hidden:true};},querySelectorAll(){return buttons;}};
const context={inboxFilter:"all"};vm.createContext(context);vm.runInContext(SOURCE,context);
context.applyInboxFilter(view,"all");
if(rows[0].hidden||!rows[1].hidden)throw new Error("default filter showed an overflow row");
context.applyInboxFilter(view,"review");
if(!rows[0].hidden||rows[1].hidden||!more.hidden||!empty.hidden)throw new Error("kind filter hid its only overflow match");
context.applyInboxFilter(view,"all");
if(rows[0].hidden||!rows[1].hidden||more.hidden)throw new Error("All did not restore the default limit");
`
	runPageScript(t, harness, block)
}

// Filter chips did not use the Inbox projection's real item kinds.
func inboxFiltersUseProductionItemKinds(t *testing.T) {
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

func inboxTabScriptRoutesAndFilters(t *testing.T) {
	block := pageScriptBlock(t, "  var inboxFilter", "\n  // A fragment names a view")
	harness := `
const vm = require("vm");
function panel(name) { return {dataset:{inboxPanel:name}, hidden:false}; }
function tab(name) { return {dataset:{inboxTab:name}, attrs:{}, setAttribute(k,v){this.attrs[k]=v;}, removeAttribute(k){delete this.attrs[k];}}; }
const panels = [panel("waiting"), panel("mail"), panel("answered"), panel("between")];
const tabs = [tab("waiting"), tab("mail"), tab("answered"), tab("between")];
const rows = [
  {dataset:{inboxKind:"decision"}, hidden:false},
  {dataset:{inboxKind:"question"}, hidden:false}
];
const filters = [
  {dataset:{inboxFilter:"all"}, attrs:{}, setAttribute(k,v){this.attrs[k]=v;}},
  {dataset:{inboxFilter:"decision"}, attrs:{}, setAttribute(k,v){this.attrs[k]=v;}},
  {dataset:{inboxFilter:"instruction"}, attrs:{}, setAttribute(k,v){this.attrs[k]=v;}}
];
const filterBar = {hidden:true};
const empty = {hidden:true};
const view = {
  dataset:{view:"inbox"},
  querySelectorAll(selector) {
    if (selector === "[data-inbox-panel]") return panels;
    if (selector === "[data-inbox-tab]") return tabs;
    if (selector === "[data-inbox-kind]") return rows;
    if (selector === "[data-inbox-filter]") return filters;
    return [];
  },
  querySelector(selector) {
    if (selector === "[data-inbox-filters]") return filterBar;
    if (selector === "[data-inbox-filter-empty]") return empty;
    return null;
  }
};
const context = {window:{location:{hash:"#inbox/mail"}}, document:{addEventListener(){}}, inboxFilter:"all"};
vm.createContext(context);
vm.runInContext(SOURCE, context);
context.syncInboxTabs(view);
if (!panels[0].hidden || panels[1].hidden || tabs[1].attrs["aria-current"] !== "page") throw new Error("mail route did not select its panel");
[["#inbox",0],["#inbox/mail",1],["#inbox/answered",2],["#inbox/between",3]].forEach(function(route) {
  context.window.location.hash = route[0]; context.syncInboxTabs(view);
  panels.forEach(function(panel, index) { if (panel.hidden !== (index !== route[1])) throw new Error("wrong panel for " + route[0]); });
  tabs.forEach(function(tab, index) { if ((tab.attrs["aria-current"] === "page") !== (index === route[1])) throw new Error("wrong current tab for " + route[0]); });
});
context.applyInboxFilter(view, "decision");
if (rows[0].hidden || !rows[1].hidden || filters[1].attrs["aria-pressed"] !== "true" || !empty.hidden || filterBar.hidden) throw new Error("decision filter did not select its rows: " + JSON.stringify({rows, filters, empty, filterBar}));
context.applyInboxFilter(view, "instruction");
if (empty.hidden || !rows[0].hidden || !rows[1].hidden) throw new Error("empty filter state was not shown");
context.window.location.hash = "#inbox-abc";
context.syncInboxTabs(view);
if (panels[0].hidden || !panels[1].hidden) throw new Error("record fragment did not return to Waiting");
`
	runPageScript(t, harness, block)
}
