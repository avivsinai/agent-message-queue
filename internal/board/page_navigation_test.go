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
	if !strings.Contains(out.String(), `<aside class="sidebar" id="sidebar"`) || strings.Contains(out.String(), `id="navigation"`) {
		t.Fatal("page does not force the sidebar without a Navigation control")
	}
}

// Page-selection review: a view saved before it left the page set must fall
// back to the configured landing view, not the first registered section.
func TestPageScriptHiddenSavedViewUsesLanding(t *testing.T) {
	block := pageScriptBlock(t, "  function selectView(focus, preserveScroll) {", "\n  function restoreFocus() {")
	harness := `
const vm = require("vm");
const work = {dataset:{view:"work"}, hidden:false, querySelector(){return null;}};
const inbox = {dataset:{view:"inbox"}, hidden:false, querySelector(){return null;}};
const root = {attributes:{}, setAttribute(name, value){this.attributes[name]=value;}};
const context = {
  views:[work, inbox], links:[], root, current:undefined, keyboardNav:false, olderToggle:null, olderGroup:null,
  document:{body:{dataset:{defaultView:"inbox"}}, getElementById(){return null;}},
  window:{location:{hash:""}, sessionStorage:{getItem(){return JSON.stringify({view:"decisions"});}, setItem(){}}, scrollTo(){}, setTimeout(fn){fn();}},
  saved:{view:"decisions"}, hashTarget(){return null;}, syncInboxTabs(){}, filter(){}, save(){}, say(){}
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
context.selectView(false);
if (context.current !== "inbox" || root.attributes["data-view"] !== "inbox" || inbox.hidden || !work.hidden) {
  throw new Error("hidden saved view did not select configured landing: " + context.current);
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
  const work = {dataset:{view:"work"}, hidden:false};
  const article = {matches(s){return s === ".team-session";}, closest(s){if (s === ".view") return team; return null;}, querySelector(){return null;}};
  const root = {attributes:{}, setAttribute(name, value){this.attributes[name]=value;}};
  let restored = null, scrolls = 0;
  const target = hasArticle ? article : null;
  const context = {
    views:[work, team], links:[], root, current:undefined, keyboardNav:false, olderToggle:null, olderGroup:null,
    document:{body:{dataset:{defaultView:"work"}}, activeElement:panelFocused ? {closest(s){return s === "[data-team-detail]" ? {hidden:false} : null;}} : null, getElementById(){return null;}},
    window:{location:{hash:hash}, amqRestoreTeamChat(view){restored=view;}, scrollTo(){scrolls++;}, setTimeout(fn){fn();}},
    saved:{view:"work"}, target, hashTarget(){return target;}, filter(){}, save(){}, say(){}
  };
  vm.createContext(context);
  vm.runInContext(SOURCE, context);
  context.selectView(false);
  if (context.current !== "teams" || restored.dataset.view !== "teams" || team.hidden || !work.hidden) {
    throw new Error(hash + " did not select the Teams view and restore its session: " + JSON.stringify({current:context.current, restored:restored && restored.dataset.view, teamHidden:team.hidden, workHidden:work.hidden}));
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

func TestPageScriptKeepsTeamIndexMarkersWithTeamScript(t *testing.T) {
	block := pageScriptBlock(t, "  function selectView(focus, preserveScroll) {", "\n  function restoreFocus() {")
	harness := `
const vm = require("vm");
function link(index) {
  return {dataset:{viewLink:"teams"}, attrs:{},
    closest(selector){return selector === ".team-index" && index ? {} : null;},
    setAttribute(name,value){this.attrs[name]=value;},
    removeAttribute(name){delete this.attrs[name];}};
}
const sidebar=link(false),first=link(true),second=link(true),links=[sidebar,first,second];
const team={dataset:{view:"teams"},hidden:false};
const work={dataset:{view:"work"},hidden:false};
const root={setAttribute(){}};
const context={
  views:[work,team],links,root,current:undefined,keyboardNav:false,olderToggle:null,olderGroup:null,
  document:{body:{dataset:{defaultView:"work"}},activeElement:null,getElementById(){return null;}},
  window:{location:{hash:"#teams"},amqRestoreTeamChat(){first.setAttribute("aria-current","page");second.removeAttribute("aria-current");},scrollTo(){},setTimeout(fn){fn();}},
  saved:{view:"work"},hashTarget(){return null;},filter(){},save(){},say(){}
};
vm.createContext(context);
vm.runInContext(SOURCE,context);
context.selectView(false);
const current=links.filter(link => link.attrs["aria-current"] === "page");
if (current.length !== 2 || sidebar.attrs["aria-current"] !== "page" || first.attrs["aria-current"] !== "page" || second.attrs["aria-current"]) {
  throw new Error("view selection overwrote Team index markers: "+JSON.stringify(links.map(link => link.attrs)));
}
`
	runPageScript(t, harness, block)
}

func TestTeamScriptSelectsLiteralAndEncodedSessionFragments(t *testing.T) {
	data, err := os.ReadFile("web/team.js")
	if err != nil {
		t.Fatal(err)
	}
	harness := `
const vm = require("vm");
const viewPanes = [];
const view = {dataset:{}, hasAttribute(){return false;}, querySelector(s){if (s === "[data-team-title]") return title; if (s === "[data-team-empty]") return empty; return null;}, querySelectorAll(s){if (s === ".team-session") return articles; if (s === "[data-team-chat]") return viewPanes; if (s === '.team-index [data-view-link="teams"]') return links.slice(0, 2); return [];}};
const articles = [];
const alpha = {id:"team/alpha", hidden:false, dataset:{teamName:"alpha", teamSession:"alpha"}, closest(s){return s === ".view" ? view : null;}};
const beta = {id:"team/beta", hidden:true, dataset:{teamName:"beta", teamSession:"beta"}, closest:s => alpha.closest(s)};
articles.push(alpha, beta);
const title = {textContent:"alpha"};
const empty = {hidden:true, textContent:""};
const chartSelections = [];
function node(href) {return {href, attrs:{}, getAttribute(){return this.href;}, setAttribute(k,v){this.attrs[k]=v;if(k === "href")this.href=v;}, removeAttribute(k){delete this.attrs[k];}};}
const links = [node("#team%2falpha"), node("#team/beta"), node("#teams")];
const byID = {"team/alpha":alpha, "team/beta":beta};
const context = {
  document:{readyState:"complete", addEventListener(){}, getElementById(id){return byID[id] || null;}, querySelector(s){if(s === '[data-primary-team]')return links[2];return s === 'section[data-view="teams"]' ? view : null;}, querySelectorAll(s){return s === '[data-view-link="teams"]' ? links : [];}},
  window:{location:{hash:"#team/beta"}, amqRenderTeamOrg(view, selectedID){chartSelections.push(selectedID);}}
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
const assert = require("assert");
assert.strictEqual(title.textContent, "beta", "title");
assert.strictEqual(alpha.hidden, true, "alpha hidden");
assert.strictEqual(beta.hidden, false, "beta hidden");
assert.strictEqual(links[1].attrs["aria-current"], "page", "beta aria-current");
assert.strictEqual(links[0].attrs["aria-current"], undefined, "alpha aria-current");
assert.strictEqual(links[2].href, "#team/beta", "top-level Teams link");
assert.strictEqual(links[2].attrs["aria-current"], undefined, "page script owns the sidebar marker");
assert.strictEqual(chartSelections.at(-1), "beta", "valid team chart selection");
context.window.location.hash = "#team/missing";
context.window.amqRestoreTeamChat(view);
assert.strictEqual(empty.hidden, false, "missing team notice shown");
assert.strictEqual(chartSelections.at(-1), null, "missing team hides chart");
context.window.location.hash = "#team%2falpha";
context.window.amqRestoreTeamChat(view);
if (title.textContent !== "alpha" || alpha.hidden || !beta.hidden || links[0].attrs["aria-current"] !== "page" || links[1].attrs["aria-current"]) {
  throw new Error("the encoded session fragment did not select alpha");
}
assert.strictEqual(links[2].href, "#team/alpha", "encoded top-level Teams link");
assert.strictEqual(empty.hidden, true, "valid team hides notice");
assert.strictEqual(chartSelections.at(-1), "alpha", "valid team restores chart");
articles.length = 0;
context.window.location.hash = "";
context.window.amqRestoreTeamChat(view);
assert.strictEqual(empty.textContent, "No teams are available.", "an empty Team page claims the route is not a team name");
// #2682 review: a browser move can reset scrollTop to zero.
const pane = {scrollTop:37, scrollHeight:1000, clientHeight:100, dataset:{teamChat:"alpha"}, listeners:{}, closest(){return {hidden:false};}, addEventListener(type, fn){this.listeners[type] = fn;}};
const moving = {querySelectorAll(s){return s === "[data-team-chat]" ? [pane] : [];}};
const parent = {insertBefore(){pane.scrollTop = 0;}};
viewPanes.push(pane); context.window.amqRestoreTeamChat(view); pane.scrollTop = 37; pane.listeners.scroll();
context.window.amqMoveTeamChat(moving, parent, null);
assert.strictEqual(pane.scrollTop, 37, "moving the original article reset the chat reading position");
const unseen = {scrollTop:0, scrollHeight:1000, clientHeight:100, dataset:{teamChat:"unseen"}, closest(){return {hidden:false};}, addEventListener(){}};
const unseenMoving = {querySelectorAll(s){return s === "[data-team-chat]" ? [unseen] : [];}};
context.window.amqMoveTeamChat(unseenMoving, {insertBefore(){}}, null);
assert.strictEqual(unseen.scrollTop, 1000, "a never-shown chat opened at its oldest message");
`
	runPageScript(t, harness, string(data))
}

// Team selection must not mark the sidebar Teams link while Work is current.
func TestTeamScriptLeavesWorkSidebarLinkCurrent(t *testing.T) {
	data, err := os.ReadFile("web/team.js")
	if err != nil {
		t.Fatal(err)
	}
	harness := `
const vm = require("vm");
const assert = require("assert");
function link(view, href) {
  return {dataset:{viewLink:view}, href, attrs:{"aria-current":"page"},
    getAttribute(name){return name === "href" ? this.href : this.attrs[name];},
    setAttribute(name, value){this.attrs[name]=value;if(name === "href")this.href=value;},
    removeAttribute(name){delete this.attrs[name];}};
}
const work = link("work", "#work"), teams = link("teams", "#teams");
delete teams.attrs["aria-current"];
const view = {dataset:{}, hasAttribute(){return false;}, querySelector(){return null;}, querySelectorAll(s){return s === ".team-session" ? [article] : [];}};
const article = {id:"team/alpha", hidden:false, dataset:{teamName:"alpha",teamSession:"alpha"}, closest(s){return s === ".view" ? view : null;}};
const document = {readyState:"complete", addEventListener(){}, getElementById(){return null;},
  querySelector(s){if(s === 'section[data-view="teams"]')return view;if(s === "[data-primary-team]")return teams;return null;},
  querySelectorAll(s){return s === '[data-view-link="teams"]' ? [teams] : [];}};
const context = {document, window:{location:{hash:"#work"}}};
vm.createContext(context);
vm.runInContext(SOURCE, context);
assert.strictEqual(work.attrs["aria-current"], "page", "Work lost its current marker");
assert.strictEqual(teams.attrs["aria-current"], undefined, "Teams is also current on Work");
`
	runPageScript(t, harness, string(data))
}

func TestNarrowLayoutHasNoOwnerFooterRule(t *testing.T) {
	if strings.Contains(pageCSS, ".sidebar-owner") {
		t.Error("the removed Owner footer still has a navigation rule")
	}
}

func pageScriptBlock(t *testing.T, start, end string) string {
	t.Helper()
	data, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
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

func runPageScript(t *testing.T, harness, block string) {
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
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("page navigation script: %v\n%s", err, out)
	}
}
