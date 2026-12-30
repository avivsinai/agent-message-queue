package board

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPageAlwaysUsesSidebarWithoutSavedChoice(t *testing.T) {
	source, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(source), "amq-board-navigation") || strings.Contains(string(source), `getElementById("navigation")`) {
		t.Fatal("page still reads or changes the saved navigation choice")
	}
	configPath := filepath.Join(t.TempDir(), "board.json")
	if err := os.WriteFile(configPath, []byte(`{"nav_layout":"top"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := LoadConfig(configPath, "")
	if len(warnings) != 0 {
		t.Fatalf("old nav_layout config warned: %v", warnings)
	}
	var out strings.Builder
	if err := WriteHTML(&out, Model{Config: cfg.Board}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `<aside class="sidebar"><nav id="sidebar"`) || strings.Contains(out.String(), `id="navigation"`) {
		t.Fatal("page does not force the sidebar without a Navigation control")
	}
}

// On a narrow screen the menu folds under a Menu button above the page. A menu
// tap opens the page at the top with that button in view, as a wide screen and
// the first load do; it does not scroll past the button to the content.
func TestPageScriptMenuTapOnNarrowScreenShowsThePage(t *testing.T) {
	block := pageScriptBlock(t, "  function selectView(focus, preserveScroll) {", "\n  function restoreFocus() {")
	harness := `
const vm = require("vm");
const heading = {tabIndex:0, setAttribute(){}, removeAttribute(){}, addEventListener(){}, focus(){}};
const rules = {dataset:{view:"rules"}, hidden:false, querySelector(s){return s === "h1" ? heading : null;}};
const inbox = {dataset:{view:"inbox"}, hidden:false, querySelector(s){return s === "h1" ? heading : null;}};
const content = {offsetTop:0};
const scrolls = [];
const context = {
  views:[inbox, rules], links:[], root:{setAttribute(){}}, current:undefined, keyboardNav:false,
  document:{body:{dataset:{defaultView:"inbox"}}, activeElement:null, getElementById(id){return id === "content" ? content : null;}},
  window:{location:{hash:"#rules"}, scrollTo(x, y){scrolls.push(y);}, setTimeout(fn){fn();}},
  saved:{}, hashTarget(){return null;}, filter(){}, save(){}, say(){}
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
for (const [name, top, focus] of [["narrow menu tap", 130, true], ["wide menu tap", 0, true], ["narrow first load", 130, false]]) {
  content.offsetTop = top; scrolls.length = 0; context.current = undefined;
  context.selectView(focus);
  if (context.current !== "rules" || scrolls.length !== 2 || scrolls.some(y => y !== 0)) {
    throw new Error(name + " scrolled to " + JSON.stringify(scrolls) + ", want 0");
  }
}
`
	runPageScript(t, harness, block)
}

// Page-selection review: a view saved before it left the page set must fall
// back to the configured landing view, not the first registered section.
func TestPageScriptHiddenSavedViewUsesLanding(t *testing.T) {
	block := pageScriptBlock(t, "  function selectView(focus, preserveScroll) {", "\n  function restoreFocus() {")
	harness := `
const vm = require("vm");
const teams = {dataset:{view:"teams"}, hidden:false, querySelector(){return null;}};
const inbox = {dataset:{view:"inbox"}, hidden:false, querySelector(){return null;}};
const root = {attributes:{}, setAttribute(name, value){this.attributes[name]=value;}};
const context = {
  views:[teams, inbox], links:[], root, current:undefined, keyboardNav:false, olderToggle:null, olderGroup:null,
  document:{body:{dataset:{defaultView:"inbox"}}, getElementById(){return null;}},
  window:{location:{hash:""}, sessionStorage:{getItem(){return JSON.stringify({view:"decisions"});}, setItem(){}}, scrollTo(){}, setTimeout(fn){fn();}},
  saved:{view:"decisions"}, hashTarget(){return null;}, filter(){}, save(){}, say(){}
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
context.selectView(false);
if (context.current !== "inbox" || root.attributes["data-view"] !== "inbox" || inbox.hidden || !teams.hidden) {
  throw new Error("hidden saved view did not select configured landing: " + context.current);
}
// A route the page does not have, such as an old #new-team or #home link, or
// #work when the page list leaves Work out, lands on the default view even when the last view read exists; an
// empty route returns to the last view read, and with none, to the default.
const rules = {dataset:{view:"rules"}, hidden:false, querySelector(){return null;}};
context.views = [rules, inbox];
for (const [hash, saved, want] of [["#work", "rules", "inbox"], ["#new-team", "rules", "inbox"], ["#home", "rules", "inbox"], ["", "rules", "rules"], ["", "", "inbox"]]) {
  context.window.location.hash = hash; context.current = undefined; context.saved = saved ? {view:saved} : {};
  context.selectView(false);
  if (context.current !== want) { throw new Error((hash || "an empty route") + " after " + (saved || "no view") + " selected " + context.current + ", want " + want); }
}
`
	runPageScript(t, harness, block)
}

func TestPageScriptTeamRouteSelectsTheViewAndScrollsItsTitle(t *testing.T) {
	block := pageScriptBlock(t, "  function selectView(focus, preserveScroll) {", "\n  function restoreFocus() {")
	harness := `
const vm = require("vm");
function run(hash, hasArticle, panelFocused) {
  const team = {dataset:{view:"teams"}, hidden:false, matches(){return false;}, closest(){return null;}, querySelector(){return null;}, scrollCount:0, scrollIntoView(){this.scrollCount++;}, focus(){}};
  const inbox = {dataset:{view:"inbox"}, hidden:false};
  const article = {matches(s){return s === ".team-session";}, closest(s){if (s === ".view") return team; return null;}, querySelector(){return null;}};
  const root = {attributes:{}, setAttribute(name, value){this.attributes[name]=value;}};
  let restored = null, scrolls = 0;
  const target = hasArticle ? article : null;
  const context = {
    views:[inbox, team], links:[], root, current:undefined, keyboardNav:false, olderToggle:null, olderGroup:null,
    document:{body:{dataset:{defaultView:"inbox"}}, activeElement:panelFocused ? {closest(s){return s === "[data-team-detail]" ? {hidden:false} : null;}} : null, getElementById(){return null;}},
    window:{location:{hash:hash}, amqRestoreTeamChat(view){restored=view;}, scrollTo(){scrolls++;}, setTimeout(fn){fn();}},
    saved:{view:"inbox"}, target, hashTarget(){return target;}, filter(){}, save(){}, say(){}
  };
  vm.createContext(context);
  vm.runInContext(SOURCE, context);
  context.selectView(false);
  if (context.current !== "teams" || restored.dataset.view !== "teams" || team.hidden || !inbox.hidden) {
    throw new Error(hash + " did not select the Teams view and restore its session: " + JSON.stringify({current:context.current, restored:restored && restored.dataset.view, teamHidden:team.hidden, inboxHidden:inbox.hidden}));
  }
  if (!panelFocused && hasArticle && (team.scrollCount !== 2 || article.tabIndex !== undefined)) {
    throw new Error(hash + " scrolled to the article instead of the shared team title");
  }
  if (panelFocused && (team.scrollCount !== 0 || scrolls !== 0)) {
    throw new Error("hash navigation overrode explicit Team panel focus: " + JSON.stringify({scrolls, teamScrolls:team.scrollCount}));
  }
}
run("#team/beta", true);
run("#team%2fbeta", true);
run("#team/missing", false);
// #2682 review: asynchronous hash navigation must not override explicit panel focus.
run("#team/beta", true, true);
`
	runPageScript(t, harness, block)
}

// Review finding: headless check of the v0.288.0 board after a user report: the sidebar Teams link stayed current next to another view's link.
func TestPageScriptKeepsTeamIndexMarkersWithTeamScript(t *testing.T) {
	block := pageScriptBlock(t, "  function selectView(focus, preserveScroll) {", "\n  function restoreFocus() {")
	harness := `
const vm = require("vm");
function link(index) {
  return {dataset:{viewLink:"teams"}, attrs:{}, classes:new Set(index ? [] : ["nav-item"]),
    get classList(){const c=this.classes;return {contains(n){return c.has(n);}, toggle(n,on){if(on)c.add(n);else c.delete(n);}};},
    getAttribute(name){return name === "href" ? (index ? "#team/a" : "#teams") : null;},
    closest(selector){return selector === ".team-index" && index ? {} : selector === "#sidebar" && !index ? {} : null;},
    setAttribute(name,value){this.attrs[name]=value;},
    removeAttribute(name){delete this.attrs[name];}};
}
const sidebar=link(false),first=link(true),second=link(true),links=[sidebar,first,second];
const team={dataset:{view:"teams"},hidden:false,querySelector(){return null;}};
const inbox={dataset:{view:"inbox"},hidden:false,querySelector(){return null;}};
const root={setAttribute(){}};
const context={
  views:[inbox,team],links,root,current:undefined,keyboardNav:false,olderToggle:null,olderGroup:null,
  document:{body:{dataset:{defaultView:"inbox"}},activeElement:null,getElementById(){return null;}},
  window:{location:{hash:"#teams"},amqRestoreTeamChat(){first.setAttribute("aria-current","page");second.removeAttribute("aria-current");},scrollTo(){},setTimeout(fn){fn();}},
  saved:{view:"inbox"},hashTarget(){return null;},filter(){},save(){},say(){}
};
vm.createContext(context);
vm.runInContext(SOURCE,context);
context.selectView(false);
const current=links.filter(link => link.attrs["aria-current"] === "page");
if (current.length !== 2 || sidebar.attrs["aria-current"] !== "page" || first.attrs["aria-current"] !== "page" || second.attrs["aria-current"]) {
  throw new Error("view selection overwrote Team index markers: "+JSON.stringify(links.map(link => link.attrs)));
}
if (!sidebar.classes.has("current")) { throw new Error("the sidebar Teams item lost its current look"); }
`
	runPageScript(t, harness, block)
}

// On a team's own page the sidebar row of that team is the current item, not
// the Teams item and not another team's row.
func TestPageScriptMarksTheSidebarTeamRowOnItsTeamPage(t *testing.T) {
	block := pageScriptBlock(t, "  function selectView(focus, preserveScroll) {", "\n  function restoreFocus() {")
	harness := `
const vm = require("vm");
function item(href) {
  const classes = new Set(["nav-item"]);
  return {dataset:{viewLink:"teams"}, attrs:{}, classes, href,
    classList:{contains(n){return classes.has(n);}, toggle(n,on){if(on)classes.add(n);else classes.delete(n);}},
    getAttribute(name){return name === "href" ? this.href : null;},
    closest(selector){return selector === "#sidebar" ? {} : null;},
    setAttribute(name,value){this.attrs[name]=value;},
    removeAttribute(name){delete this.attrs[name];}};
}
// The template escapes the slash of a team route.
const teams=item("#teams"), alpha=item("#team%2falpha"), beta=item("#team%2fbeta"), links=[teams,alpha,beta];
const team={dataset:{view:"teams"},hidden:false,querySelector(){return null;}};
const inbox={dataset:{view:"inbox"},hidden:false,querySelector(){return null;}};
function run(hash) {
  const context={
    views:[inbox,team],links,root:{setAttribute(){}},current:undefined,keyboardNav:false,olderToggle:null,olderGroup:null,
    document:{body:{dataset:{defaultView:"inbox"}},activeElement:null,getElementById(){return null;}},
    window:{location:{hash},scrollTo(){},setTimeout(fn){fn();}},
    saved:{view:"inbox"},hashTarget(){return null;},filter(){},save(){},say(){}
  };
  vm.createContext(context);
  vm.runInContext(SOURCE,context);
  context.selectView(false);
  return links.filter(link => link.attrs["aria-current"] === "page" && link.classes.has("current"));
}
let current = run("#team%2Fbeta");
if (current.length !== 1 || current[0] !== beta) { throw new Error("#team/beta marked " + JSON.stringify(current.map(l => l.href))); }
current = run("#teams");
if (current.length !== 1 || current[0] !== teams) { throw new Error("#teams marked " + JSON.stringify(current.map(l => l.href))); }
`
	runPageScript(t, harness, block)
}

func TestNarrowLayoutHasNoOwnerFooterRule(t *testing.T) {
	if strings.Contains(pageCSS, ".sidebar-owner") {
		t.Error("the removed Owner footer still has a navigation rule")
	}
}

// pageScriptBlock is the part of the page's script (every embedded script
// file, in load order) from start up to end.
func pageScriptBlock(t *testing.T, start, end string) string {
	t.Helper()
	return sourceBlock(t, pageJS, start, end)
}

// scriptFileBlock is the part of one embedded script file from start up to end.
func scriptFileBlock(t *testing.T, name, start, end string) string {
	t.Helper()
	return sourceBlock(t, assetText(t, name), start, end)
}

func sourceBlock(t *testing.T, source, start, end string) string {
	t.Helper()
	from := strings.Index(source, start)
	if from < 0 {
		t.Fatalf("script start %q not found", start)
	}
	to := strings.Index(source[from:], end)
	if to < 0 {
		t.Fatalf("script end %q not found", end)
	}
	return source[from : from+to]
}

// inboxScriptWith is inbox.js with inner helpers added to window.amqInbox,
// for a test that drives them directly; the page itself calls only the
// exported ones.
func inboxScriptWith(t *testing.T, names ...string) string {
	t.Helper()
	const export = "window.amqInbox = {"
	source := assetText(t, "inbox.js")
	if strings.Count(source, export) != 1 {
		t.Fatalf("inbox.js does not export window.amqInbox once")
	}
	extra := ""
	for _, name := range names {
		extra += name + ": " + name + ", "
	}
	return strings.Replace(source, export, export+extra, 1)
}

// freshScript is the page's own freshness check, for a harness that runs a
// later part of the page script with its own confirmedAt and window.
func freshScript(t *testing.T) string {
	return pageScriptBlock(t, "  function fresh() {", "  function ageText(")
}

// runPageScript runs harness with SOURCE set to block and returns what the
// script printed.
func runPageScript(t *testing.T, harness, block string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise page navigation")
	}
	harness = strings.Replace(harness, "SOURCE", strconv.Quote(block), 1)
	// Large live-view harnesses exceed the Linux argv limit. Node reads the
	// script from stdin, so adding a regression does not move that limit.
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("page navigation script: %v\n%s", err, out)
	}
	return string(out)
}
