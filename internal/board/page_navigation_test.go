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
	if !strings.Contains(out.String(), `data-navigation="sidebar"`) || strings.Contains(out.String(), `id="navigation"`) {
		t.Fatal("page does not force the sidebar without a Navigation control")
	}
}

func TestPageScriptAppearanceDefault(t *testing.T) {
	block := pageScriptBlock(t, `  var theme = document.body.dataset.appearance || "system";`, "\n  function manualCopy")
	harness := `
const vm = require("vm");
function run(configured, saved) {
  const appearance = {value:""};
  const root = {attributes:{}, setAttribute(name,value){this.attributes[name]=value;}, removeAttribute(name){delete this.attributes[name];}};
  const context = {
    root,
    document:{body:{dataset:{appearance:configured}}, getElementById(){return appearance;}, addEventListener(){}},
    window:{localStorage:{getItem(){return saved;}}}
  };
  vm.createContext(context);
  vm.runInContext(SOURCE, context);
  return (root.attributes["data-theme"] || "system") + ":" + appearance.value;
}
if (run("light", null) !== "light:light") throw new Error("configured light default was not applied");
if (run("light", "dark") !== "dark:dark") throw new Error("saved appearance choice did not win");
if (run("", null) !== "system:system") throw new Error("empty configuration did not preserve system appearance");
`
	runPageScript(t, harness, block)
}

// Page-selection review: a view saved before it left the page set must fall
// back to the configured landing view, not the first registered section.
func TestPageScriptHiddenSavedViewUsesLanding(t *testing.T) {
	block := pageScriptBlock(t, "  function selectView(focus, preserveScroll) {", "\n  function restoreFocus() {")
	harness := `
const vm = require("vm");
const decisions = {dataset:{view:"decisions"}, hidden:false, querySelector(){return null;}};
const home = {dataset:{view:"home"}, hidden:false, querySelector(){return null;}};
const root = {attributes:{}, setAttribute(name, value){this.attributes[name]=value;}};
const context = {
  views:[decisions, home], links:[], root, current:undefined, keyboardNav:false, olderToggle:null, olderGroup:null,
  document:{body:{dataset:{defaultView:"home"}}, getElementById(){return null;}},
  window:{location:{hash:""}, sessionStorage:{getItem(){return JSON.stringify({view:"flow"});}, setItem(){}}, scrollTo(){}, setTimeout(fn){fn();}},
  saved:{view:"flow"}, hashTarget(){return null;}, filter(){}, placeSecondary(){}, save(){}, say(){}
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
context.selectView(false);
if (context.current !== "home" || root.attributes["data-view"] !== "home" || home.hidden || !decisions.hidden) {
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
  const team = {dataset:{view:"team"}, hidden:false, matches(){return false;}, closest(){return null;}, querySelector(){return null;}, scrollCount:0, scrollIntoView(){this.scrollCount++;}, focus(){}};
  const flow = {dataset:{view:"flow"}, hidden:false};
  const article = {matches(s){return s === ".team-session";}, closest(s){if (s === ".view") return team; return null;}, querySelector(){return null;}};
  const root = {attributes:{}, setAttribute(name, value){this.attributes[name]=value;}};
  let restored = null, scrolls = 0;
  const target = hasArticle ? article : null;
  const context = {
    views:[flow, team], links:[], root, current:undefined, keyboardNav:false, olderToggle:null, olderGroup:null,
    document:{body:{dataset:{defaultView:"flow"}}, activeElement:panelFocused ? {closest(s){return s === "[data-team-detail]" ? {hidden:false} : null;}} : null, getElementById(){return null;}},
    window:{location:{hash:hash}, amqRestoreTeamChat(view){restored=view;}, scrollTo(){scrolls++;}, setTimeout(fn){fn();}},
    saved:{view:"flow"}, target, hashTarget(){return target;}, filter(){}, placeSecondary(){}, save(){}, say(){}
  };
  vm.createContext(context);
  vm.runInContext(SOURCE, context);
  context.selectView(false);
  if (context.current !== "team" || restored.dataset.view !== "team" || team.hidden || !flow.hidden) {
    throw new Error(hash + " did not select the Team view and restore its session: " + JSON.stringify({current:context.current, restored:restored && restored.dataset.view, teamHidden:team.hidden, flowHidden:flow.hidden}));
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

func TestTeamScriptSelectsLiteralAndEncodedSessionFragments(t *testing.T) {
	data, err := os.ReadFile("web/team.js")
	if err != nil {
		t.Fatal(err)
	}
	harness := `
const vm = require("vm");
const viewPanes = [];
const view = {dataset:{}, hasAttribute(){return false;}, querySelector(s){if (s === "[data-team-title]") return title; if (s === "[data-team-empty]") return empty; return null;}, querySelectorAll(s){if (s === ".team-session") return articles; if (s === "[data-team-chat]") return viewPanes; return [];}};
const articles = [];
const alpha = {id:"team/alpha", hidden:false, dataset:{teamName:"alpha", teamSession:"alpha"}, closest(s){return s === ".view" ? view : null;}};
const beta = {id:"team/beta", hidden:true, dataset:{teamName:"beta", teamSession:"beta"}, closest:s => alpha.closest(s)};
articles.push(alpha, beta);
const title = {textContent:"alpha"};
const empty = {hidden:true, textContent:""};
const chartSelections = [];
function node(href) {return {href, attrs:{}, getAttribute(){return this.href;}, setAttribute(k,v){this.attrs[k]=v;if(k === "href")this.href=v;}, removeAttribute(k){delete this.attrs[k];}};}
const links = [node("#team%2falpha"), node("#team/beta"), node("#view-team")];
const byID = {"team/alpha":alpha, "team/beta":beta};
const context = {
  document:{readyState:"complete", addEventListener(){}, getElementById(id){return byID[id] || null;}, querySelector(s){if(s === '[data-primary-team]')return links[2];return s === 'section[data-view="team"]' ? view : null;}, querySelectorAll(s){return s === '[data-view-link="team"]' ? links : [];}},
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
assert.strictEqual(links[2].attrs["aria-current"], "page", "Teams aria-current");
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

// A narrow configured page keeps the navigation's separator at this boundary.
func TestConfiguredNarrowOwnerUsesOnlyNavigationRule(t *testing.T) {
	const rule = "@media (max-width: 959px) {\n  body:has(.sidebar-brand) .sidebar-owner { border-top: 0; }\n"
	if !strings.Contains(pageCSS, rule) {
		t.Error("configured narrow Owner footer adds a second rule beside the navigation border")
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
