package board

import (
	"os"
	"strings"
	"testing"
)

// Gap map v11 #3: a newer live generation used to wait for another click.
// The replacement must retain the reader's state without reloading the page.
func TestPageScriptNewerSnapshotReplacesCardsInPlace(t *testing.T) {
	data, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	// The pre-fix source has no restoration helper. Keep the harness boundary
	// compatible so the same behavioral assertion fails on that source.
	restorationEnd := "  restoreContentState(false);"
	if !strings.Contains(string(data), restorationEnd) {
		restorationEnd = "  // A click on a view link opens the view itself"
	}
	updateEnd := "  refreshButtons.forEach(function (button) { button.addEventListener"
	if !strings.Contains(string(data), updateEnd) {
		updateEnd = "  function check() {"
	}
	block := pageScriptBlock(t, "  function save() {", "  var olderToggle") + "\n" +
		pageScriptBlock(t, "  function selectView", restorationEnd) + "\n" +
		pageScriptBlock(t, "  var states =", updateEnd)
	harness := `
const vm = require("vm");
const assert = require("assert");
let stored = "", activeElement, currentViews, modelElement, currentTime = {dateTime:"2026-12-11T12:00:00Z", dataset:{confirmed:"2026-12-11T12:00:00Z"}, replaceWith(next){currentTime = next;}}, reloads = 0;
const scrolls = [], statuses = [], fetches = [];
function search(view) {
  return {id:"flow-search", value:"", view,
    matches(s){return s === ".view-search";}, closest(s){return s === ".view" ? this.view : null;},
    focus(){activeElement = this;}, getClientRects(){return [1];}, addEventListener(){}};
}
function disclosure(view) {
  return {id:"record-details", open:true, view,
    matches(s){return s === "details";}, closest(s){return s === ".view" ? this.view : null;}, addEventListener(){}};
}
function focusedButton(view) {
  return {id:"card-action", view,
    matches(){return false;}, closest(s){return s === ".view" ? this.view : null;},
    focus(){activeElement = this;}, getClientRects(){return [1];}};
}
function view(title) {
  const node = {id:"view-flow", dataset:{view:"flow"}, hidden:false, title,
    matches(s){return s === ".view";}, closest(){return null;},
    querySelector(s){if (s === ".view-search") return node.search; return null;},
    querySelectorAll(){return [];},
    replaceWith(next){currentViews[currentViews.indexOf(node)] = next;}};
  node.search = search(node);
  node.details = disclosure(node);
  node.button = focusedButton(node);
  return node;
}
const oldView = view("Old card"), newView = view("New card");
currentViews = [oldView];
oldView.search.value = "needle";
const currentContent = {querySelector(){return null;}, prepend(){}};
const nextContent = {querySelector(){return null;}};
const nextTime = {dateTime:"2026-12-11T12:01:00Z", dataset:{confirmed:"2026-12-11T12:01:00Z"}, replaceWith(){}};
const nextModel = {generation:2, published_at:"2026-12-11T12:01:00Z", confirmed_at:"2026-12-11T12:01:00Z", catalogue:[]};
const nextDocument = {
  body:{dataset:{defaultView:"flow"}}, documentElement:{},
  querySelector(s){if (s === ".mast-gen time") return nextTime; return null;},
  querySelectorAll(s){return s === "main#content > section.view" ? [newView] : [];},
  getElementById(id){if (id === "model") return {textContent:JSON.stringify(nextModel)}; if (id === "content") return nextContent; return {replaceWith(){}};}
};
const document = {
  body:{dataset:{defaultView:"flow"}}, documentElement:{classList:{toggle(){}}},
  get activeElement(){return activeElement;}, set activeElement(node){activeElement = node;},
  querySelector(s){if (s === ".view:not([hidden]) .view-search") return currentViews[0].search; if (s === ".mast-gen time") return currentTime; if (["#publication-warning", ".board-identity", ".header-freshness", "#site-nav", "#page-tools", ".sidebar-meta time"].includes(s)) return {replaceWith(){}}; return null;},
  querySelectorAll(s){
    if (s === ".view" || s === "main#content > section.view") return currentViews;
    if (s === ".item-details[open]") return currentViews[0].details.open ? [currentViews[0].details] : [];
    if (s === "[data-dispatch-form]") return [];
    return [];
  },
  getElementById(id){
    if (id === "content") return currentContent;
    if (id === "view-flow") return currentViews[0];
    if (id === "flow-search") return currentViews[0].search;
    if (id === "card-action") return currentViews[0].button;
    if (id === "record-details") return currentViews[0].details;
    if (["model", "freshness-window", "board-tasks"].includes(id)) return modelElement;
    return null;
  }
};
modelElement = {replaceWith(next){modelElement = next;}};
const window = {
  location:{hash:"#view-flow", reload(){reloads++;}},
  sessionStorage:{getItem(){return stored;}, setItem(key, value){stored = value;}},
  scrollX:12, scrollY:240, pageXOffset:12, pageYOffset:240,
  scrollTo(x, y){scrolls.push([x, y]); this.scrollX = x; this.scrollY = y;},
  setTimeout(fn){fn();}
};
const context = {
  storageKey:"test", writeAuthority:null, writeToken:"", document, window, root:{classList:{add(){}}, setAttribute(){}}, links:[], current:"flow",
  olderToggle:null, olderGroup:null, secondary:null, snapshot:{generation:1, published_at:"2026-12-11T12:00:00Z"},
  saved:{}, views:currentViews, attachableTasks:new Map(), taskLabels:new Map(),
  filter(){}, placeSecondary(){}, hashTarget(){return null;}, restoreReplacedControls(){}, addTask(){},
  timeNode:{replaceWith(){}}, publishedAt:0, confirmedAt:0, staleNode:null, freshnessNode:{replaceWith(){}}, freshnessWindow:1800,
  tick(){}, stateError(value){if (value) console.log("STATE_ERROR");}, stateText(value){statuses.push(value); console.log("STATUS", value);},
  DOMParser:function(){this.parseFromString = function(){return nextDocument;};},
  fetch(url){
    fetches.push(url);
    if (url === "pane.json") return Promise.resolve({ok:true, json(){return Promise.resolve({generation:2, generated_at:"2026-12-11T12:01:00Z", published_at:"2026-12-11T12:01:00Z", confirmed_at:"2026-12-11T12:01:00Z", stale:false, published_age_seconds:0, sources:[]});}});
    if (url === "") return Promise.resolve({ok:true, text(){return Promise.resolve("<html></html>");}});
    throw new Error("unexpected fetch " + url);
  }
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
(async function(){
  activeElement = oldView.button;
  await context.check();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(currentViews[0].title, "New card", "newer generation did not replace the card");
  assert.strictEqual(currentViews[0].search.value, "needle", "search text was lost");
  assert.strictEqual(currentViews[0].details.open, true, "open disclosure was closed");
  assert.strictEqual(activeElement, currentViews[0].button, "focused control was not restored");
  assert.deepStrictEqual(scrolls[scrolls.length - 1], [12, 240], "scroll was not restored");
  assert.strictEqual(reloads, 0, "the update reloaded the page");
  assert.deepStrictEqual(fetches, ["pane.json", ""], "the update did not fetch the rendered generation");
})().catch(function(error){console.error(error.stack); process.exitCode = 1;});
`
	runPageScript(t, harness, block)
}

// A replacement must not turn an indeterminate dispatch into a new action ID.
// Only a form for the same action, item, session, and expected assignment is kept.
func TestPageScriptReplacementRetainsExactDispatchAttempt(t *testing.T) {
	block := pageScriptBlock(t, "  function applyFreshPage(page) {", "  function updateSnapshot(model)")
	harness := `
const vm = require("vm");
const assert = require("assert");
const brief = {value:"keep this brief"};
const oldForm = {dataset:{dispatchForm:"dispatch.assign", item:"work-1", session:"", actionId:"A-01234567-abcdef012345", draft:"saved-signature"},
  querySelector(selector){return selector === "[data-dispatch-brief]" ? brief : null;}};
const nextForm = {dataset:{dispatchForm:"dispatch.assign", item:"work-1", session:""}, replaceWith(node){this.replacement = node;}};
const oldView = {replaceWith(){}};
const nextView = {querySelectorAll(selector){return selector === "[data-dispatch-form]" ? [nextForm] : [];}};
const time = {dateTime:"2026-12-11T12:01:00Z", dataset:{confirmed:"2026-12-11T12:01:00Z"}, replaceWith(){}};
const nextDocument = {
  body:{dataset:{defaultView:"flow"}},
  querySelector(selector){return selector === ".mast-gen time" ? time : null;},
  getElementById(id){return id === "content" ? {querySelector(){return null;}} : {replaceWith(){}};}
};
const currentContent = {querySelector(){return null;}};
const context = {
  document:{
    body:{dataset:{}},
    querySelector(selector){return selector === ".mast-gen time" ? time : selector === "[data-write-token]" ? null : null;},
    querySelectorAll(selector){
      if (selector === "main#content > section.view") return [oldView];
      if (selector === "[data-dispatch-form]") return [oldForm];
      return [];
    },
    getElementById(id){return id === "content" ? currentContent : {replaceWith(){}};}
  },
  window:{sessionStorage:{getItem(){return JSON.stringify({view:"flow", focus:"card-action", focusView:"", scroll:{x:12,y:240}});}, setItem(){}}},
  writeAuthority:null, writeToken:"", snapshot:{}, saved:{}, current:"flow", storageKey:"test",
  save(){}, restoreReplacedControls(){}, restoreContentState(){}, tick(){}, stateError(){}, stateText(){},
  attachableTasks:new Map(), taskLabels:new Map(), addTask(){}, publishedAt:0, confirmedAt:0,
  staleNode:null, freshnessNode:null, freshnessWindow:1800, timeNode:null, secondary:null
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
context.applyFreshPage({document:nextDocument, model:{generation:2, catalogue:[]}, views:[nextView]});
assert.strictEqual(nextForm.replacement, oldForm, "the exact live dispatch form was not retained");
assert.strictEqual(oldForm.dataset.actionId, "A-01234567-abcdef012345");
assert.strictEqual(oldForm.dataset.draft, "saved-signature");
assert.strictEqual(brief.value, "keep this brief");
nextForm.replacement = null;
nextForm.dataset.expect = "changed-assignment";
context.applyFreshPage({document:nextDocument, model:{generation:3, catalogue:[]}, views:[nextView]});
assert.strictEqual(nextForm.replacement, null, "a changed assignment retained an obsolete retry form");
`
	runPageScript(t, harness, block)
}
