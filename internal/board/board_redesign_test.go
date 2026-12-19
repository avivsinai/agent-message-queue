package board

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestRedesignShellAndMachineCompatibility(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "routes and removals", run: redesignShellRoutesAndRemovals},
		{name: "links on every page set", run: redesignLinksResolveOnEveryPageSet},
		{name: "documented machine views", run: redesignKeepsDocumentedMachineViews},
	} {
		t.Run(test.name, test.run)
	}
}

func TestBoardRoutesKeepFocusAndServerDestinations(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "New team Cancel", run: newTeamCancelKeepsServerRoute},
		{name: "Inbox heading focus", run: pageScriptRouteFocusesInboxHeading},
	} {
		t.Run(test.name, test.run)
	}
}

func redesignShellRoutesAndRemovals(t *testing.T) {
	var out strings.Builder
	if err := WriteLiveHTML(&out, Model{}); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{
		`class="app"`, `id="sidebar"`, `New team`, `Needs you`, `Your teams`, `This Mac`,
		`href="#new-team"`, `href="#inbox"`, `href="#teams"`, `href="#work"`,
		`href="#rules"`, `href="#health"`, `href="#usage"`,
		`id="live"`, `id="live-fail"`, `Try again`,
		`data-view="new-team"`, `data-view="inbox"`, `data-view="teams"`,
		`data-view="work"`, `data-view="rules"`, `data-view="health"`, `data-view="usage"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("redesign shell does not contain %q", want)
		}
	}
	if strings.Contains(html, `href="#view-`) {
		t.Error("a rendered page retains a legacy view-prefixed link")
	}
	assertNoDanglingFragments(t, html)
	for _, unwanted := range []string{
		`id="refresh"`, `id="sidebar-refresh"`, `id="appearance"`, `What changed`,
		`href="#view-home"`, `href="#view-decisions"`, `href="#view-coders"`,
		`href="#view-floor"`, `href="#view-requests"`, `href="#view-projects"`,
		`href="#view-roadmap"`, `href="#view-history"`, `href="#view-sources"`,
		`data-view="home"`, `data-view="decisions"`, `data-view="coders"`,
		`data-view="floor"`, `data-view="requests"`, `data-view="projects"`,
		`data-view="roadmap"`, `data-view="history"`, `data-view="sources"`,
	} {
		if strings.Contains(html, unwanted) {
			t.Errorf("old board UI remains at %q", unwanted)
		}
	}
}

// New team Cancel rewrote its server-rendered Inbox destination.
func newTeamCancelKeepsServerRoute(t *testing.T) {
	script, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(script), "#view-") {
		t.Fatal("New team Cancel is rewritten to a legacy view route")
	}
}

func redesignLinksResolveOnEveryPageSet(t *testing.T) {
	for _, pages := range [][]string{nil, {"flow"}, {"status"}, {"inbox", "flow"}} {
		var out strings.Builder
		if err := WriteLiveHTML(&out, Model{Config: Config{Pages: pages}}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), `href="#view-`) {
			t.Errorf("page set %v retains a legacy view-prefixed link", pages)
		}
		assertNoDanglingFragments(t, out.String())
	}
}

func pageScriptRouteFocusesInboxHeading(t *testing.T) {
	block := pageScriptBlock(t, "  var inboxFilter", "\n  function restoreFocus() {")
	harness := `
const vm = require("vm");
const heading = {tabIndex:0, setAttribute(){}, removeAttribute(){}, addEventListener(){}, focus(){context.focused = this;}};
const inbox = {dataset:{view:"inbox"}, hidden:false, querySelector(selector){return selector === "h1" ? heading : null;}, querySelectorAll(){return [];}};
const details = {open:false};
const answeredHeading = {tabIndex:0, closest(selector){return selector === "details" ? details : null;}, focus(){context.focused = this;}};
const answered = {matches(){return false;}, closest(selector){return selector === ".view" ? inbox : null;}, querySelector(selector){return selector === "h2" ? answeredHeading : null;}, scrollIntoView(){}};
const work = {dataset:{view:"work"}, hidden:false, querySelector(){return null;}};
const root = {setAttribute(){}};
const context = {
  views:[inbox, work], links:[], root, current:undefined, keyboardNav:true, olderToggle:null, olderGroup:null,
  document:{body:{dataset:{defaultView:"inbox"}}, activeElement:null, getElementById(id){return id === "inbox/answered" ? answered : null;}, addEventListener(){}},
  window:{location:{hash:"#inbox"}, sessionStorage:{setItem(){}}, scrollTo(){}, setTimeout(fn){fn();}},
  saved:{}, hashTarget(){return null;}, filter(){}, save(){}, say(){}
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
context.selectView(true);
if (context.focused !== heading) throw new Error("Inbox route did not focus its h1");
// Answered focused a heading inside closed details.
context.window.location.hash = "#inbox/answered"; context.selectView(true);
if (!details.open || context.focused !== answeredHeading) throw new Error("Answered heading stayed inside closed details");
`
	runPageScript(t, harness, block)
}

func redesignKeepsDocumentedMachineViews(t *testing.T) {
	names := ViewNames()
	for _, name := range []string{
		"newteam", "inbox", "home", "decisions", "flow", "coders", "floor", "team",
		"cost", "status", "models", "requests", "orders", "instructions", "projects",
		"roadmap", "history", "sources", "next",
	} {
		if !slices.Contains(names, name) {
			t.Errorf("documented machine view %q was removed", name)
		}
	}
}
