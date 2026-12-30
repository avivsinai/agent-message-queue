package board

import (
	"slices"
	"strings"
	"testing"
)

func TestRedesignShellRoutesAndRemovals(t *testing.T) {
	var out strings.Builder
	if err := WriteLiveHTML(&out, Model{}); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{
		`<div class="shell" id="app">`, `id="sidebar"`, `<span class="brand-kit">AMQ board</span>`,
		`href="#inbox"`, `href="#teams"`,
		`href="#rules"`, `href="#health"`, `href="#usage"`,
		`id="live"`, `id="live-fail"`, `Try again`,
		`data-view="inbox"`, `data-view="teams"`,
		`data-view="rules"`, `data-view="health"`, `data-view="usage"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("redesign shell does not contain %q", want)
		}
	}
	if strings.Contains(html, `href="#view-`) {
		t.Error("a rendered page retains a legacy view-prefixed link")
	}
	assertNoDanglingFragments(t, html)
	// The sidebar is one flat list and the team rows; it has no group headings.
	sidebar := sourceBlock(t, html, `<nav id="sidebar"`, `</nav>`)
	for _, group := range []string{`Needs you`, `Your teams`, `This Mac`, `nav-group`} {
		if strings.Contains(sidebar, group) {
			t.Errorf("sidebar keeps the old group %q", group)
		}
	}
	for _, unwanted := range []string{
		`id="refresh"`, `id="sidebar-refresh"`, `id="appearance"`, `What changed`,
		`id="menu-btn"`, `class="topbar"`,
		`href="#view-home"`, `href="#view-decisions"`, `href="#view-coders"`,
		`href="#view-floor"`, `href="#view-requests"`, `href="#view-projects"`,
		`href="#view-roadmap"`, `href="#view-history"`, `href="#view-sources"`,
		`data-view="decisions"`, `data-view="coders"`,
		`data-view="floor"`, `data-view="requests"`, `data-view="projects"`,
		`data-view="roadmap"`, `data-view="history"`, `data-view="sources"`,
		// The owner dropped the Work page; what needs the owner is in the Inbox.
		`href="#work"`, `data-view="work"`, `data-view-link="work"`,
		// The owner dropped the Home page; the Inbox is the landing page.
		`href="#home"`, `data-view="home"`, `data-view-link="home"`, `data-home-greeting`,
		// The owner dropped the New team page; teams are set up from the terminal.
		`href="#new-team"`, `data-view="new-team"`, `data-view-link="new-team"`, `>New team<`,
	} {
		if strings.Contains(html, unwanted) {
			t.Errorf("old board UI remains at %q", unwanted)
		}
	}
}

func TestPageScriptRouteFocusesInboxHeading(t *testing.T) {
	block := pageScriptBlock(t, "  function hashTarget() {", "\n  function restoreFocus() {")
	harness := `
const vm = require("vm");
const heading = {tabIndex:0, setAttribute(){}, removeAttribute(){}, addEventListener(){}, focus(){context.focused = this;}};
const inbox = {dataset:{view:"inbox"}, hidden:false, querySelector(selector){return selector === "h1" ? heading : null;}, querySelectorAll(){return [];}};
const details = {open:false};
const answeredHeading = {tabIndex:0, closest(selector){return selector === "details" ? details : null;}, focus(){context.focused = this;}};
const answered = {matches(){return false;}, closest(selector){return selector === ".view" ? inbox : null;}, querySelector(selector){return selector === "h2" ? answeredHeading : null;}, scrollIntoView(){}};
const teams = {dataset:{view:"teams"}, hidden:false, querySelector(){return null;}};
const root = {setAttribute(){}};
const context = {
  views:[inbox, teams], links:[], root, current:undefined, keyboardNav:true, olderToggle:null, olderGroup:null,
  document:{body:{dataset:{defaultView:"inbox"}}, activeElement:null, getElementById(id){return id === "inbox/answered" ? answered : null;}, addEventListener(){}},
  window:{location:{hash:"#inbox"}, sessionStorage:{setItem(){}}, scrollTo(){}, setTimeout(fn){fn();}},
  saved:{}, hashTarget(){return null;}, filter(){}, save(){}, say(){},
  // The browser provides URLSearchParams; the Inbox team filter reads ?team= with it.
  URLSearchParams
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
context.selectView(true);
if (context.focused !== heading) throw new Error("Inbox route did not focus its h1");
// Review finding: Answered focuses a visible heading, not one inside closed details.
context.window.location.hash = "#inbox/answered"; context.selectView(true);
if (!details.open || context.focused !== answeredHeading) throw new Error("Answered heading stayed inside closed details");
`
	runPageScript(t, harness, block)
}

// The redesign left documented machine views without regression coverage.
func TestRedesignKeepsDocumentedMachineViews(t *testing.T) {
	names := ViewNames()
	for _, name := range []string{
		"newteam", "inbox", "home", "decisions", "flow", "coders", "floor", "team",
		"cost", "status", "models", "requests", "orders", "instructions",
		"history", "sources", "next",
	} {
		if !slices.Contains(names, name) {
			t.Errorf("documented machine view %q was removed", name)
		}
	}
}
