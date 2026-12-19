package board

import (
	"strings"
	"testing"
	"time"
)

func TestInboxTabsKeepServerFallbackAndRealRequestStates(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{
		Items: []OwnerItem{
			{ID: "decision", Kind: "question", Title: "Pick a path", Options: []OwnerOption{{Label: "A"}}, Since: now.Add(-time.Hour)},
			{ID: "permission", Kind: "question", Title: "Allow a tool", ToolApproval: &InboxToolApproval{}, Since: now.Add(-2 * time.Hour)},
			{ID: "instruction", Kind: "instruction", Title: "Keep the rule", Since: now.Add(-3 * time.Hour)},
			{ID: "question", Kind: "question", Title: "Plain question", Since: now.Add(-4 * time.Hour)},
		},
		Answered: []AnsweredItem{{ID: "answered", Title: "Answered question", Answer: "Use A", AnsweredAt: now.Add(-time.Hour)}},
		Mail:     []OwnerMail{{Session: "s1", Unread: 2, OldestAgeSeconds: 60}},
		OldMail:  &OwnerOldMail{Rows: []OwnerMail{{Session: "s2", Unread: 3, OldestAgeSeconds: 120}}},
	}}
	m.Inbox.OldMail.Unread = 3
	request := func(id string, assessed bool, replies []string) Request {
		return Request{
			Message: Message{ID: id, Kind: "question", Subject: "Subject " + id, From: "lead", To: []string{"worker"}, Created: now.Add(-time.Hour).Format(time.RFC3339)},
			Sender:  &Participant{Session: "s1", Handle: "lead"},
			Recipients: []RequestRecipient{
				{Session: "s1", Handle: "worker", Scoped: true, LaterAssessed: assessed, DirectReplies: replies},
				{Session: "s1", Handle: reservedHuman, Scoped: true, LaterAssessed: assessed},
			},
			read: &Action{Label: "thread", Command: "amq thread --id p2p/lead__worker"},
		}
	}
	m.Requests.Recent = []Request{request("open", true, nil), request("replied", true, []string{"answer"}), request("unknown", false, nil)}
	page := buildInboxHTMLPage(m, "", map[string]bool{"teams": true, "work": true})
	if page.MailUnread != 5 || page.BetweenOpen != 1 || page.BetweenReplied != 1 || page.BetweenUnknown != 1 {
		t.Fatalf("tab counts = mail %d, open %d, replied %d, unknown %d", page.MailUnread, page.BetweenOpen, page.BetweenReplied, page.BetweenUnknown)
	}
	counts := map[string]int{}
	for _, filter := range page.Filters {
		counts[filter.Kind] = filter.Count
	}
	for kind, want := range map[string]int{"all": 4, "decision": 1, "question": 1, "instruction": 1, "permission": 1} {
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
		`data-inbox-kind="decision"`, `data-inbox-kind="permission"`, `data-inbox-kind="instruction"`, `data-inbox-kind="question"`,
		"No reply yet", "Reply observed", "Replies not assessed", "amq thread --id p2p/lead__worker", "5 new",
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
	if strings.Contains(html, "amq thread --id p2p/lead__worker --team") {
		t.Fatal("Between agents uses an invented --team flag")
	}
}

func TestInboxTabScriptRoutesAndFilters(t *testing.T) {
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
