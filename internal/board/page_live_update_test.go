package board

import (
	"os"
	"testing"
)

// Live owner overlays clear private DOM immediately and retry until a matching page is accepted.
// Gap map v11 #3: a newer live generation used to wait for another click.
// The replacement must retain the reader's state without reloading the page.
func TestPageScriptNewerSnapshotReplacesCardsInPlace(t *testing.T) {
	data, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	harness := `const vm = require("vm");
const assert = require("assert");
let stored = "", activeElement, modelElement, currentTime;
let reloads = 0, poll, holdPending = false, holdEnd, refreshClick, paneGate;
const scrolls = [], statuses = [], fetches = [];
const deniedStorage = {getItem(){throw new Error("denied");}, setItem(){throw new Error("denied");}, removeItem(){throw new Error("denied");}};
function element(properties = {}) {
  return Object.assign({dataset:{}, hidden:false, textContent:"", value:"", classList:{add(){},remove(){},toggle(){}},
    setAttribute(name, value){this["attr_" + name] = value;}, removeAttribute(name){delete this["attr_" + name];}, style:{setProperty(){}}, hasAttribute(name){return this["attr_" + name] !== undefined;}, getAttribute(name){return this["attr_" + name] === undefined ? null : this["attr_" + name];},
    addEventListener(){}, getClientRects(){return [1];}, focus(){activeElement = this;},
    cloneNode(){return this;}, isEqualNode(other){return this === other;},
    matches(){return false;}, closest(){return null;}, querySelector(){return null;}, querySelectorAll(){return [];}}, properties);
}
function search(view) {
  return element({id:"flow-search", view, matches(s){return s === ".view-search";},
    closest(s){return s === ".view" ? this.view : null;}});
}
function disclosure(view, id) {
  const summary = element({view, closest(s){if (s === "summary") return this; if (s === ".view") return this.view; return null;}});
  const node = element({id:id === undefined ? "record-details" : id, open:false, view, summary,
    matches(s){return s === "details" || s === ".item-details" || s === "details.item-details";},
    closest(s){return s === ".view" ? this.view : null;},
    querySelector(s){if (s === "summary") return summary; if (s === "[data-dispatch-form]") return node.dispatch; return null;}});
  node.dispatch = {dataset:{dispatchForm:"dispatch.assign",item:"item-1",session:"",expect:""},closest(s){return s === ".item-details" ? node : null;}};
  summary.parentElement = node;
  return node;
}
function focusedButton(view) {
  return element({id:"card-action", view, closest(s){return s === ".view" ? this.view : null;}});
}
function sendForm(view, handle) {
  const text = element({value:view.title + " default"});
  const kind = element({value:"todo"});
  return element({view, dataset:{ownerSend:"", session:"", handle}, text, kind,
    querySelector(s){if (s === "[data-owner-send-text]") return text; if (s === "[data-owner-send-kind]") return kind; return null;}});
}
function inboxRow(id, labels) {
  const controls = element(), optionsNode = element();
  const result = element(), note = element();
  const buttons = (labels || ["Ship it", "Hold"]).map(label => ({dataset:{option:label}, disabled:false}));
  const checkInput = {value:""}, checkButton = {dataset:{}, textContent:""};
  const check = element({hidden:true, querySelector(s){return s === "input" ? checkInput : s === "button" ? checkButton : null;}});
  return element({id:id || "question-1", dataset:{question:id || "question-1"}, staleCalls:0, optionsNode,
    closest(s){return s === ".view" ? this.view : null;},
    querySelector(s){if (s === ".answer-controls" || s === ".answer-controls .answer-result" || s === ".answer-result") {this.staleCalls++; return result;} if (s === ".answer-controls .answer-note" || s === ".answer-note") return note; if (s === ".check-thread") return check; return null;},
    querySelectorAll(s){if (s.includes("[data-option]")) return buttons; if (s === ".options, .own-words, .audit-choices, .audit-batch-actions") return [optionsNode]; return [];}});
}
function toolRow(id) {
  const row = inboxRow(id);
  delete row.dataset.question;
  row.dataset.toolApproval = "tool-1";
  return row;
}
function launchRow(view) {
  const result = element();
  const start = element({addEventListener(type, fn){if (type === "click") row.launchBound++;}});
  const row = element({view, dataset:{session:"session-1"}, launchBound:0,
    querySelector(s){return s === ".session-launch-result" ? result : null;},
    querySelectorAll(s){return s === "[data-launch-start]" ? [start] : [];}});
  return row;
}
let currentViews = [];
const ownerSection = element({id:"view-instructions", innerHTML:"private owner words"});
Object.defineProperty(ownerSection, "innerHTML", {get(){return this.textContent;}, set(value){this.textContent = value;}});
let failPage = false, pageOverlayOverride = "", holdPage = null;
function view(title) {
  let node;
  node = element({id:"view-flow", dataset:{view:"flow", writeToken:title === "Old card" ? "old-token" : "new-token"}, title,
    matches(s){return s === ".view";},
    querySelector(s){if (s === ".view-search") return node.search; if (s === ".view:not([hidden])") return node; return null;},
    querySelectorAll(s){
      if (s === ".item-details") return [node.details, node.openDetails];
      if (s === "[data-owner-send-form]") return [node.send, node.sameSend];
      if (s === ".session-launch") return [node.launch];
      if (s === ".item-details[open]") return node.openDetails.open ? [node.openDetails] : [];
      return [];
    },
    replaceWith(next){currentViews[currentViews.indexOf(node)] = next; window.scrollY = 0;}});
  node.search = search(node);
  node.details = disclosure(node, node.title === "Old card" ? "record-details" : "");
  node.button = focusedButton(node);
  node.send = sendForm(node, "reviewer");
  node.openDetails = disclosure(node, "open-details");
  node.openDetails.open = title === "Old card";
  node.sameSend = sendForm(node, "same-reviewer");
  node.launch = launchRow(node);
  return node;
}
const oldView = view("Old card"), newView = view("New card"), thirdView = view("Third card");
currentViews.push(oldView);

oldView.send.text.value = "unsent owner draft";
oldView.send.dataset.actionId = "A-01234567-abcdef012345";
oldView.send.dataset.draft = "todo\nunsent owner draft";
oldView.sameSend.text.value = "same target draft";
oldView.sameSend.dataset.actionId = "A-01234567-abcdef012345";
oldView.sameSend.dataset.draft = "todo\nsame target draft";
newView.send.dataset.handle = "different-reviewer";
const row = inboxRow();
function inboxView(rows) {
  let node;
  node = element({id:"view-inbox", dataset:{view:"inbox", writeToken:"old-token"}, rows,
    matches(s){return s === ".view";},
    querySelectorAll(s){if (s === "[data-question]") return rows.filter(row => row.dataset.question); if (s === "[data-question], [data-overrule], [data-tool-approval], [data-dialog-item], [data-permlearn-item]") return rows; if (s === "[data-question], [data-overrule], [data-tool-approval], [data-dialog-item]") return rows.filter(row => !row.dataset.permlearnItem); return s.includes("[data-permlearn-item]") ? rows.filter(row => row.dataset.question || row.dataset.permlearnItem) : [];},
    replaceWith(next){if (activeElement && activeElement.closest && activeElement.closest(".view") === node) activeElement = document.body; currentViews[currentViews.indexOf(node)] = next; window.scrollY = 0;}});
  rows.forEach(function(row){row.view = node;});
  return node;
}
const inbox = inboxView([row]), nextInbox = inboxView([inboxRow("question-1"), inboxRow("question-2")]);
const thirdInbox = inboxView([toolRow("tool-old"), inboxRow("question-1", ["Different"]), inboxRow("question-2")]);
const fourthInbox = inboxView([toolRow("tool-new"), inboxRow("question-2")]);
const fifthInbox = inboxView([toolRow("tool-new-2"), inboxRow("question-2")]);
const deliveryInboxes = [8, 9, 10].map(generation => inboxView([toolRow("tool-delivery-" + generation), inboxRow("question-2")]));
currentViews.push(inbox);
newView.dataset.writeToken = "new-token";
const currentContent = element({querySelector(s){if (s === ".view:not([hidden]) .view-search") return currentViews[0].search; return null;}, prepend(){}, querySelectorAll(s){if (s.includes("[data-question]")) return currentViews[1].rows; return [];}});
const nextContent = element({querySelector(){return null;}});
const permlearnRow = inboxRow("permlearn-question");
delete permlearnRow.dataset.question;
permlearnRow.dataset.permlearnItem = "queue#permlearn";
permlearnRow.dataset.permlearnQuestion = "question-1";
permlearnRow.dataset.permlearnDigest = "digest-1";
const permlearnInbox = inboxView([toolRow("tool-permlearn"), permlearnRow]);
const nextTime = element({dateTime:"2026-12-11T12:01:00Z", dataset:{confirmed:"2026-12-11T12:01:00Z"}, replaceWith(){}});
const nextModel = {generation:2, overlay_revision:"overlay-1", answerHoldMs:20000, inbox:{get count(){return nextModel.generation === 2 || nextModel.generation === 11 ? 2 : 0;}}, published_at:"2026-12-11T12:01:00Z", confirmed_at:"2026-12-11T12:01:00Z", catalogue:[]};
const nextDocument = {
  get title(){return nextModel.generation === 2 || nextModel.generation === 11 ? "(2) demo · AMQ" : "demo · AMQ";},
  body:{dataset:{defaultView:"flow", get answerHoldMs(){return String(nextModel.answerHoldMs);}}}, documentElement:{},
  querySelector(s){if (s === ".mast-gen time") return nextTime; return null;},
  querySelectorAll(s){return s === "main#content > section.view" ? (nextModel.generation === 2 ? [newView, nextInbox] : nextModel.generation === 11 || nextModel.generation === 12 ? [newView, permlearnInbox] : nextModel.generation >= 8 ? [newView, deliveryInboxes[Math.min(nextModel.generation - 8, 2)]] : nextModel.generation >= 7 ? [newView, fifthInbox] : nextModel.generation >= 5 ? [newView, fourthInbox] : [thirdView, thirdInbox]) : [];},
  getElementById(id){if (id === "model") return {textContent:JSON.stringify(Object.assign({}, nextModel, {overlay_revision:pageOverlayOverride || nextModel.overlay_revision}))}; if (id === "content") return nextContent; if (id === "view-inbox") return currentViews[1]; return element({replaceWith(){}});}
};
const document = {
  title:"demo · AMQ",
  body:{dataset:{defaultView:"flow", answerHoldMs:"15000"}}, documentElement:{classList:{toggle(){},add(){}}, setAttribute(){}, removeAttribute(){}, style:{setProperty(){}}, hasAttribute(name){return name === "data-live";}},
  get activeElement(){return activeElement;}, set activeElement(node){activeElement = node;},
  querySelector(s){
    if (s === ".view:not([hidden]) .view-search") return currentViews[0].search;
    if (s === ".view:not([hidden])") return currentViews.find(v => !v.hidden) || currentViews[0];
    if (s === ".mast-gen time") return currentTime;
    if (s === "[data-write-token]") return currentViews[0];
    if (s === "#refresh" || s === "#sidebar-refresh") return refresh;
    if (["#publication-warning", ".board-identity", ".header-freshness", "#site-nav", "#page-tools", ".sidebar-meta time"].includes(s)) return element({replaceWith(){}});
    return null;
  },
  querySelectorAll(s){
    if (s === ".view" || s === "main#content > section.view") return currentViews;
    if (s === "#view-inbox [data-question]") return currentViews[1].rows.filter(row => row.dataset.question);
    if (s === "#view-inbox [data-question], #view-inbox [data-permlearn-item]") return currentViews[1].rows.filter(row => row.dataset.question || row.dataset.permlearnItem);
    if (s === "#view-inbox [data-question], #view-inbox [data-overrule]" || s === "#view-inbox [data-question], #view-inbox [data-overrule], #view-inbox [data-tool-approval]" || s === "#view-inbox [data-question], #view-inbox [data-overrule], #view-inbox [data-tool-approval], #view-inbox [data-dialog-item]") return currentViews[1].rows.filter(row => !row.dataset.permlearnItem);
    if (s === ".view-search") return [currentViews[0].search];
    if (s === "#refresh, #sidebar-refresh") return [refresh];
    if (s === "#live-state, #sidebar-live-state") return [liveState];
    if (s === ".item-details[open]") return [currentViews[0].details, currentViews[0].openDetails].filter(n => n.open);
    if (s === ".view:not([hidden])") return currentViews.find(v => !v.hidden) || currentViews[0];
    if (s === "[data-owner-send-form]") return [currentViews[0].send, currentViews[0].sameSend];
    if (s === "[data-dispatch-form]") return [currentViews[0].details.dispatch];
    if (s === ".session-launch") return [currentViews[0].launch];
    return [];
  },
  getElementById(id){
    if (id === "view-instructions") return ownerSection;
    if (id === "content") return currentContent;
    if (id === "view-flow") return currentViews[0];
    if (id === "view-inbox") return currentViews[1];
    if (id === "flow-search" || id === "search-flow") return currentViews[0].search;
    if (id === "card-action") return currentViews[0].button;
    if (id === "record-details") return currentViews[0].details;
    if (id === currentViews[0].openDetails.id) return currentViews[0].openDetails;
    if (id === "card-action") return currentViews[0].button;
    if (["model", "freshness-window", "board-tasks"].includes(id)) return modelElement;
    return (currentViews[1] && currentViews[1].rows || []).find(r => r.id === id) || null;
  },
  addEventListener(){}
};
const refresh = element({addEventListener(type, fn){if (type === "click") { poll = fn; refreshClick = fn; }}});
const liveState = element();
Object.defineProperty(liveState, "textContent", {get(){return statuses[statuses.length - 1] || "";}, set(value){statuses.push(value);}});
currentTime = element({dateTime:"2026-12-11T12:00:00Z", dataset:{confirmed:"2026-12-11T12:00:00Z"}, replaceWith(next){currentTime = next;}});
modelElement = element({replaceWith(next){modelElement = next;}});
const window = {
  location:{hash:"#view-flow", reload(){reloads++;}},
  sessionStorage:deniedStorage, localStorage:deniedStorage,
  scrollX:12, scrollY:240, pageXOffset:12, pageYOffset:240,
  scrollTo(x, y){scrolls.push([x, y]); this.scrollX = x; this.scrollY = y;},
  setTimeout(){return 0;}, setInterval(fn, ms){if (ms === 15000) poll = fn; return 0;},
  addEventListener(name, fn){if (name === "amq-hold-end") holdEnd = fn;},
  matchMedia(){return {matches:false, addEventListener(){}};},
  amqInboxKeys:{pending(){return holdPending;}, restoreOption(row, label){
    const buttons = row.querySelectorAll("[data-option]"), index = buttons.findIndex(button => button.dataset.option === label);
    if (index < 0) { row.dataset.reselectRequired = "true"; return false; }
    delete row.dataset.reselectRequired; row.dataset.armedOption = String(index + 1); return true;
  }, requireReselect(row){delete row.dataset.armedOption; row.dataset.reselectRequired = "true";}}
};
const context = {
  document, window, console, Map, WeakMap, JSON, Date, Promise, Error, history:{},
  root:{classList:{add(){}}, setAttribute(){}, removeAttribute(){}, style:{setProperty(){}}, hasAttribute(name){return name === "data-live";}},
  navigator:{onLine:true, clipboard:null},
  DOMParser:function(){this.parseFromString = function(){return nextDocument;};},
  fetch(url){
    if (url === "refresh") {return Promise.resolve({ok:true, json(){return Promise.resolve({ok:true});}});}
    fetches.push(url);
    if (url === "pane.json") {
      const respond = () => ({ok:true, json(){return Promise.resolve({generation:nextModel.generation, overlay_revision:nextModel.overlay_revision, generated_at:"2026-12-11T12:01:00Z", published_at:"2026-12-11T12:01:00Z", confirmed_at:"2026-12-11T12:01:00Z", stale:false, published_age_seconds:0, answer_hold_ms:nextModel.answerHoldMs, sources:nextModel.sources || []});}});
      return paneGate ? paneGate.then(respond) : Promise.resolve(respond());
    }
    if (url === "") {
      if (holdPage) return holdPage;
      if (failPage) return Promise.reject(new Error("HTML failed"));
      return Promise.resolve({ok:true, text(){return Promise.resolve("<html></html>");}});
    }
    throw new Error("unexpected fetch " + url);
  }
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
(async function(){
  oldView.search.value = "needle";
  row.dataset.armedOption = "2";
  activeElement = oldView.button;
  assert.strictEqual(typeof poll, "function", "live poll was not registered");
  await refreshClick();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(currentViews[0], newView, "newer generation did not replace the card");
  assert.strictEqual(document.title, "(2) demo · AMQ", "live title did not gain the Inbox count");
  assert.strictEqual(newView.search.value, "needle", "search was not restored");
  assert.strictEqual(newView.openDetails.open, true, "open disclosure was closed");
  assert.strictEqual(activeElement, newView.button, "ordinary focused button was not restored");
  assert.strictEqual(nextInbox.rows[0].dataset.armedOption, "2", "the armed option was lost on replacement");
  assert.strictEqual(nextInbox.rows[1].dataset.armedOption, undefined, "an option armed a different question");
  assert.strictEqual(document.body.dataset.answerHoldMs, "20000", "the open page kept the old answer hold");
  newView.details.open = true;
  activeElement = newView.details.summary;
  nextModel.generation = 3;
  await refreshClick();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(newView.details.open, true, "dispatch disclosure closed before replacement");
  assert.strictEqual(currentViews[0], thirdView, "second generation did not replace the card");
  assert.strictEqual(document.title, "demo · AMQ", "live title retained a zero Inbox count");
  assert.strictEqual(currentViews[0].details.open, true, "open dispatch disclosure was not restored");
  assert.strictEqual(activeElement, currentViews[0].details.summary, "focused summary was not restored");
  assert.strictEqual(thirdInbox.rows[1].dataset.reselectRequired, "true", "a changed option did not require reselection");
  newView.details.dispatch.dataset.item = "different-item";
  activeElement = newView.details.summary;
  newView.openDetails.open = false;
  newView.details.open = false;
  currentViews[currentViews.indexOf(thirdView)] = newView;
  nextModel.generation = 4;
  await refreshClick();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.notStrictEqual(activeElement, thirdView.details.summary, "missing dispatch key focused an unrelated item");
  assert.strictEqual(window.scrollY, 240, "pre-swap scroll was overwritten by selectView");
  assert.deepStrictEqual(scrolls[scrolls.length - 1], [12, 240], "scroll was not restored");
  assert.strictEqual(reloads, 0, "the update reloaded the page");
  assert.strictEqual(newView.launch.launchBound, 1, "first replacement launch control was not bound");
  assert.strictEqual(thirdView.launch.launchBound, 2, "second replacement launch control was not rebound");
  delete thirdInbox.rows[1].dataset.reselectRequired;
  assert.strictEqual(nextInbox.rows[0].staleCalls, 1, "first replacement inbox row was not restored");
  assert.strictEqual(thirdInbox.rows[0].staleCalls, 2, "second replacement inbox row was not restored again");
  assert.strictEqual(thirdView.sameSend.text.value, "same target draft", "owner draft was lost without storage");
  assert.strictEqual(thirdView.sameSend.dataset.actionId, "A-01234567-abcdef012345", "exact owner retry ID was lost");
  assert.strictEqual(thirdView.sameSend.dataset.draft, "todo\nsame target draft", "owner retry draft was lost");
  assert.strictEqual(thirdView.send.dataset.actionId, undefined, "changed target inherited an old retry ID");
  assert.strictEqual(thirdView.send.text.value, "Third card default", "changed target inherited an old draft");
  assert.strictEqual(currentViews[0].dataset.writeToken, "new-token", "write token was not refreshed");
  assert.deepStrictEqual(fetches, ["pane.json", "", "pane.json", "", "pane.json", ""], "the updates did not fetch the rendered generations");
  let before = fetches.length;
  nextModel.overlay_revision = "overlay-2";
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "an overlay-only change did not refresh the open tab");
  before = fetches.length;
  nextModel.overlay_revision = "overlay-degraded";
  nextModel.sources = [{name:"board-state", status:"degraded", detail:"owner state unavailable"}];
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "a degraded overlay did not replace the old rows");
  assert.strictEqual(liveState.textContent, "owner state unavailable", "the degraded reason was not restored");
  before = fetches.length;
  nextModel.overlay_revision = "overlay-1";
  nextModel.sources = [];
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "overlay recovery did not refresh the open tab");
  before = fetches.length;
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 1, "an identical overlay refetched the full page");
  ownerSection.innerHTML = "private owner words";
  nextModel.overlay_revision = "overlay-failed";
  failPage = true;
  let rejectHeld;
  holdPage = new Promise(function(resolve, reject){rejectHeld = reject;});
  before = fetches.length;
  const heldPoll = poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(ownerSection.innerHTML.includes("private owner words"), false, "held HTML retained private DOM");
  holdPage = null;
  rejectHeld(new Error("held HTML failed"));
  await heldPoll;
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "failed HTML was not attempted");
  before = fetches.length;
  ownerSection.innerHTML = "private owner words";
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "failed HTML revision was accepted prematurely");
  assert.strictEqual(ownerSection.innerHTML.includes("private owner words"), false, "retry retained private DOM");
  failPage = false;
  before = fetches.length;
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "HTML recovery did not refresh");
  before = fetches.length;
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 1, "recovered revision was not retained");
  ownerSection.innerHTML = "private owner words";
  nextModel.overlay_revision = "overlay-mismatch";
  pageOverlayOverride = "wrong-overlay";
  before = fetches.length;
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "mismatched HTML was not attempted");
  assert.strictEqual(ownerSection.innerHTML.includes("private owner words"), false, "mismatched HTML retained private DOM");
  before = fetches.length;
  ownerSection.innerHTML = "private owner words";
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "mismatched HTML revision was accepted prematurely");
  pageOverlayOverride = "";
  before = fetches.length;
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "matched HTML recovery did not refresh");
  ownerSection.innerHTML = "private owner words";
  nextModel.overlay_revision = "overlay-transient";
  pageOverlayOverride = "wrong-overlay";
  before = fetches.length;
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "transient overlay mismatch was not attempted");
  nextModel.overlay_revision = "overlay-mismatch";
  pageOverlayOverride = "";
  before = fetches.length;
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "return to the accepted revision did not restore the cleared overlay");
  const tick0 = () => new Promise(function(resolve){setTimeout(resolve, 0);}); let p0;
  // The hold starts while the overlay refresh is in flight.
  ownerSection.innerHTML = "private owner words";
  nextModel.overlay_revision = "overlay-mid-hold";
  let releasePage;
  holdPage = new Promise(function(resolve){releasePage = resolve;});
  p0 = fetches.length;
  const inflight = poll();
  await tick0();
  assert.strictEqual(ownerSection.innerHTML.includes("private owner words"), false, "in-flight overlay invalidation kept private DOM");
  holdPending = true;
  holdPage = null;
  releasePage({ok:true, text(){return Promise.resolve("<html></html>");}});
  await inflight; await tick0();
  ownerSection.innerHTML = "stale words after skip";
  holdPending = false;
  await holdEnd(); await tick0();
  assert.strictEqual(fetches.length - p0, 4, "skipped overlay refresh was not retried after the hold");
  assert.strictEqual(ownerSection.innerHTML.includes("stale words"), false, "overlay retry did not clear again");
  p0 = fetches.length;
  await poll(); await tick0();
  assert.strictEqual(fetches.length - p0, 1, "retried overlay revision was not accepted");
  let deliveryBase = fetches.length;
  holdPending = true;
  ownerSection.innerHTML = "private owner words";
  nextModel.overlay_revision = "overlay-during-hold";
  await poll();
  assert.strictEqual(fetches.length, deliveryBase + 1, "a pending answer hold skipped the overlay poll");
  assert.strictEqual(currentViews[1], thirdInbox, "a pending answer hold replaced its card");
  assert.strictEqual(ownerSection.innerHTML.includes("private owner words"), false, "a pending answer hold kept invalidated private DOM");
  deliveryBase += 1;
  await refreshClick();
  assert.strictEqual(fetches.length, deliveryBase, "refresh ran during a pending answer hold");
  assert.strictEqual(statuses[statuses.length - 1], "Refresh waits for the pending answer", "refresh silence hid the pending answer");
  holdPending = false;
  await holdEnd();
  deliveryBase += 1;
  assert.strictEqual(fetches.length, deliveryBase + 1, "the last hold end did not resume polling");
  nextModel.answerHoldMs = 25000;
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(document.body.dataset.answerHoldMs, "25000", "a config-only hold change did not reach the page");
  assert.strictEqual(fetches.length, deliveryBase + 3, "same-generation hold change did not refresh");
  nextModel.generation = 5;
  let releasePane;
  paneGate = new Promise(function(resolve){releasePane = resolve;});
  const pendingCheck = poll();
  holdPending = true;
  releasePane(); paneGate = null;
  await pendingCheck;
  assert.strictEqual(currentViews[1], thirdInbox, "a poll that started before the hold replaced its card");
  assert.strictEqual(fetches.length, deliveryBase + 4, "the pending hold did not stop the page fetch");
  deliveryBase -= 1;
  holdPending = false;
  delete thirdInbox.rows[1].dataset.reselectRequired;
  thirdInbox.rows[1].dataset.armedOption = "1";
  thirdInbox.rows[2].dataset.armedOption = "2";
  activeElement = thirdInbox.rows[1];
  nextModel.generation = 6;
  await refreshClick();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(currentViews[1], fourthInbox, "the settled card was not removed");
  assert.strictEqual(activeElement, fourthInbox.rows[1], "focus stayed on the removed answered card");
  assert.strictEqual(fourthInbox.rows[1].dataset.reselectRequired, "true", "focus carried an armed answer to another question");
  assert.strictEqual(fourthInbox.rows[1].dataset.armedOption, undefined, "focus reselection kept an armed answer");
  assert.strictEqual(fetches.length, deliveryBase + 7, "the settled-card update did not finish");
  nextModel.generation = 7;
  await refreshClick();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fifthInbox.rows[1].dataset.reselectRequired, "true", "a later update cleared reselection");
  assert.strictEqual(fifthInbox.rows[1].dataset.armedOption, undefined, "a later update re-armed the reselected card");
  assert.strictEqual(fetches.length, deliveryBase + 9, "the reselection update did not finish");
  for (const [index, state] of ["sending", "sent", "unconfirmed"].entries()) {
    const before = currentViews[1].rows[1];
    activeElement = before;
    before.dataset.delivery = state;
    before.querySelector(".answer-result").textContent = state + " result";
    before.querySelector(".answer-note").textContent = state + " note";
    if (state === "unconfirmed") {
      const check = before.querySelector(".check-thread");
      check.hidden = false;
      check.querySelector("input").value = "amq trace --id request-1";
      check.querySelector("button").dataset.command = "amq trace --id request-1";
      check.querySelector("button").textContent = "Copy thread command (Run from the project folder)";
    }
    nextModel.generation = 8 + index;
    await refreshClick();
    await new Promise(function(resolve){setTimeout(resolve, 0);});
    assert.strictEqual(currentViews[1], deliveryInboxes[index], state + " replacement failed: " + statuses[statuses.length - 1]);
    const restored = deliveryInboxes[index].rows[1];
    assert.strictEqual(restored.dataset.delivery, state, state + " state was lost on replacement");
    assert.strictEqual(restored.querySelector(".answer-result").textContent, state + " result", state + " result was lost");
    assert.strictEqual(restored.querySelector(".answer-note").textContent, state + " note", state + " note was lost");
    assert.ok(restored.querySelectorAll("[data-option]").every(button => button.disabled), state + " controls were re-enabled");
    if (state === "sent") assert.strictEqual(restored.optionsNode.hidden, true, "sent options were shown again");
    if (state === "unconfirmed") {
      const check = restored.querySelector(".check-thread");
      assert.strictEqual(check.hidden, false, "unconfirmed Check Thread receipt was lost");
      assert.strictEqual(check.querySelector("input").value, "amq trace --id request-1", "Check Thread command was lost");
      assert.strictEqual(check.querySelector("button").dataset.command, "amq trace --id request-1", "Check Thread copy command was lost");
      assert.strictEqual(check.querySelector("button").textContent, "Copy thread command (Run from the project folder)", "Check Thread button text was lost");
    }
    assert.strictEqual(fetches.length, deliveryBase + 11 + index * 2, state + " replacement did not finish");
  }
  activeElement = null;
  const learning = currentViews[1].rows[1];
  delete learning.dataset.question;
  learning.dataset.permlearnItem = "queue#permlearn";
  learning.dataset.permlearnQuestion = "question-1";
  learning.dataset.permlearnDigest = "digest-1";
  learning.dataset.permlearnActionId = "A-01234567-abcdef012345";
  learning.dataset.delivery = "unconfirmed";
  learning.setAttribute("aria-busy", "true");
  learning.querySelector(".answer-result").textContent = "Block submitted; awaiting receipt";
  nextModel.generation = 11;
  await refreshClick();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(currentViews[1], permlearnInbox, "manual permission-learning replacement failed");
  const learningRestored = permlearnInbox.rows[1];
  assert.strictEqual(learningRestored.dataset.permlearnQuestion, "question-1");
  assert.strictEqual(learningRestored.dataset.permlearnDigest, "digest-1");
  assert.strictEqual(learningRestored.dataset.permlearnActionId, "A-01234567-abcdef012345");
  assert.strictEqual(learningRestored.dataset.delivery, "unconfirmed", "permission-learning delivery was lost");
  assert.strictEqual(learningRestored.getAttribute("aria-busy"), "true", "permission-learning in-flight marker was lost");
  assert.strictEqual(learningRestored.querySelector(".answer-result").textContent, "Block submitted; awaiting receipt", "permission-learning result was lost");
  assert.strictEqual(document.title, "(2) demo · AMQ", "permission-learning Inbox count did not reach the live title");
  const completedLearningInbox = inboxView([toolRow("tool-permlearn-complete"), permlearnRow]);
  nextModel.generation = 12;
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(currentViews[1], permlearnInbox, "busy permission-learning state was replaced automatically");
  learningRestored.removeAttribute("aria-busy");
  nextDocument.querySelectorAll = function(s){return s === "main#content > section.view" ? [newView, completedLearningInbox] : [];};
  nextModel.generation = 13;
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  await poll();
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(currentViews[1], completedLearningInbox, "permission-learning replacement failed after the busy marker cleared");
  assert.strictEqual(completedLearningInbox.rows[1].dataset.delivery, "unconfirmed", "permission-learning delivery was not restored after replacement");
  assert.strictEqual(completedLearningInbox.rows[1].querySelector(".answer-result").textContent, "Block submitted; awaiting receipt", "permission-learning result was not restored after replacement");
  assert.strictEqual(completedLearningInbox.rows[1].getAttribute("aria-busy"), null, "a completed permission-learning write kept its busy marker");
  assert.strictEqual(completedLearningInbox.rows[1].dataset.permlearnActionId, "A-01234567-abcdef012345", "permission-learning retry id was not restored after replacement");
})().catch(function(error){console.error(error.stack); process.exitCode = 1;});
`
	runPageScript(t, harness, string(data))
}

func TestPageScriptFocusMoveRequiresNewSelection(t *testing.T) {
	block := pageScriptBlock(t, "    restoreReplacedInbox = function", "    restoreReplacedInbox();") + "\nthis.restoreFocusMove = restoreReplacedInbox;"
	harness := `const vm = require("vm");
const assert = require("assert");
[
  {name:"two armed", leavingArmed:true, nextArmed:true},
  {name:"only next armed", leavingArmed:false, nextArmed:true},
  {name:"neither armed", leavingArmed:false, nextArmed:false}
].forEach(function(item){
  let reselected = 0;
  const next = {id:"next", dataset:{question:"next", armedOption:item.nextArmed ? "2" : undefined}, focus(){}};
  const inbox = {querySelectorAll(){return [next];}};
  const context = {
    saved:{focus:"leaving"}, rows(){return [];}, restoreAwayControls(){},
    document:{getElementById(id){return id === "view-inbox" ? inbox : null;}},
    window:{amqInboxKeys:{requireReselect(row){
      reselected++; delete row.dataset.armedOption; row.dataset.reselectRequired = "true";
    }}}
  };
  vm.createContext(context); vm.runInContext(SOURCE, context);
  const armed = new Map();
  if (item.leavingArmed) armed.set("leaving", "Allow");
  if (item.nextArmed) armed.set("next", "Deny");
  context.restoreFocusMove(0, armed, item.leavingArmed);
  assert.strictEqual(reselected, 1, item.name + " did not require reselection");
  assert.strictEqual(next.dataset.reselectRequired, "true", item.name + " lost reselection");
  assert.strictEqual(next.dataset.armedOption, undefined, item.name + " kept an armed answer");
});
`
	runPageScript(t, harness, block)
}

// A replacement must not turn an indeterminate dispatch into a new action ID.
// Only a form for the same action, item, session, and expected assignment is kept.
func TestPageScriptReplacementRetainsExactDispatchAttempt(t *testing.T) {
	block := pageScriptBlock(t, "  function applyFreshPage(page) {", "  function captureSnapshotScrollAnchor()")
	harness := `
const vm = require("vm");
const assert = require("assert");
const brief = {value:"keep this brief"};
const oldForm = {dataset:{dispatchForm:"dispatch.assign", item:"work-1", session:"", actionId:"A-01234567-abcdef012345", draft:"saved-signature"},
  querySelector(selector){return selector === "[data-dispatch-brief]" ? brief : null;}};
const nextForm = {dataset:{dispatchForm:"dispatch.assign", item:"work-1", session:""}, replaceWith(node){this.replacement = node;}};
const oldView = {replaceWith(){}};
const nextView = {dataset:{view:"flow"}, cloneNode(){return this;}, querySelectorAll(selector){return selector === "[data-dispatch-form]" ? [nextForm] : [];}};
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
  window:{sessionStorage:{getItem(){return JSON.stringify({view:"flow", focus:"card-action", focusView:"", scroll:{x:12,y:240}});}, setItem(){}}, localStorage:{getItem(){return null;}, setItem(){}}, setTimeout(fn){fn();}},
  applyTheme(){},
  writeAuthority:null, writeToken:"", snapshot:{}, saved:{}, current:"flow", storageKey:"test", serverViews:{},
  captureSnapshotScrollAnchor(){return {x:12,y:240,id:""};}, restoreSnapshotScrollAnchor(){},
  save(){}, restoreOrderControls(){}, restoreReplacedControls(){}, restoreReplacedInbox(){}, captureAnswerDeliveries(){return new Map();}, restoreContentState(){}, syncOwnerNoticeButton(){}, notifyOwnerItems(){}, tick(){}, stateError(){}, stateText(){},
  dispatchKey(form){return [form.dataset.dispatchForm, form.dataset.item, form.dataset.session || "", form.dataset.expect || ""].join("\u0000");},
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

func TestPageScriptSnapshotUpdateInteractionGuard(t *testing.T) {
	block := pageScriptBlock(t, "  function snapshotOwnerActionPending() {", "  function scheduleSnapshotResume()")
	harness := `
const vm = require("vm");
const assert = require("assert");
let rows = [], fields = [], opened = null, busy = null, held = false;
let hidden = false, selection = {isCollapsed:true}, now = 10000;
function row(dataset, audit) {return {dataset, querySelector(){return audit || null;}};}
const control = {closest(selector){return selector === "main#content, nav.navigation" || selector.includes("input") ? this : null;}};
const focusedButton = {id:"", closest(selector){return selector === "main#content, nav.navigation" ? this : null;}};
const refreshControl = {closest(selector){return selector === "#refresh, #sidebar-refresh" || selector === "main#content, nav.navigation" ? this : null;}};
const document = {
  get hidden(){return hidden;}, activeElement:null,
  querySelector(selector){
    if (selector === "dialog[open], .card-sheet[open]") return opened;
    if (selector.includes("aria-busy")) return busy;
    return null;
  },
  querySelectorAll(selector){
    if (selector.includes("[data-question]")) return rows;
    if (selector === "input, textarea, select") return fields;
    return [];
  }
};
const context = {
  document,
  window:{amqInboxKeys:{pending(){return held;}}, getSelection(){return selection;}},
  Date:{now(){return now;}},
  lastSnapshotInteraction:0, snapshotPointerActive:false
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
function idle() {
  rows = []; fields = []; opened = null; busy = null; held = false;
  hidden = false; selection = {isCollapsed:true};
  document.activeElement = null;
  context.lastSnapshotInteraction = 0; context.snapshotPointerActive = false;
}
idle();
assert.strictEqual(context.snapshotUpdateBlocked(), false, "an idle page was blocked");
const cases = [
  ["hidden tab", () => {hidden = true;}],
  ["armed answer", () => {rows = [row({armedOption:"1"})];}],
  ["held answer", () => {held = true;}],
  ["in-flight answer", () => {rows = [row({delivery:"sending"})];}],
  ["dialog denial confirm", () => {rows = [row({dialogConfirm:"deny"})];}],
  ["gate denial confirm", () => {rows = [row({gateConfirm:"deny"})];}],
  ["running action busy state", () => {busy = {};}],
  ["focused text control", () => {document.activeElement = control;}],
  ["open dialog", () => {opened = {};}],
  ["dirty text", () => {fields = [{type:"text", value:"changed", defaultValue:""}];}],
  ["dirty checkbox", () => {fields = [{type:"checkbox", checked:true, defaultChecked:false}];}],
  ["selected text", () => {selection = {isCollapsed:false};}],
  ["recent keyboard activity", () => {context.lastSnapshotInteraction = now - 500;}],
  ["active pointer gesture", () => {context.snapshotPointerActive = true;}]
];
for (const [name, arrange] of cases) {
  idle(); arrange();
  assert.strictEqual(context.snapshotUpdateBlocked(), true, name + " did not defer replacement");
}
idle();
context.noteSnapshotInteraction({type:"wheel"});
assert.strictEqual(context.lastSnapshotInteraction, now, "wheel activity did not start the quiet window");
context.noteSnapshotInteraction({type:"keydown"});
assert.strictEqual(context.snapshotUpdateBlocked(), true, "keyboard activity did not defer replacement");
idle();
context.noteSnapshotInteraction({type:"pointerdown"});
assert.strictEqual(context.snapshotPointerActive, true);
context.noteSnapshotInteraction({type:"pointerup"});
assert.strictEqual(context.snapshotPointerActive, false, "pointer release left a gesture active");
idle();
fields = [{id:"appearance", tagName:"SELECT", options:[{selected:true, defaultSelected:false}]}];
assert.strictEqual(context.snapshotUpdateBlocked(), false, "a saved appearance choice looked like a draft");
fields = [{readOnly:true, value:"generated command", defaultValue:""}];
assert.strictEqual(context.snapshotUpdateBlocked(), false, "a readonly copy command looked like a draft");
fields = [{tagName:"SELECT", selectedIndex:0, options:[{selected:true, defaultSelected:false}]}];
assert.strictEqual(context.snapshotUpdateBlocked(), false, "an untouched select looked dirty");
fields = [{tagName:"SELECT", selectedIndex:1, options:[{selected:false, defaultSelected:false}, {selected:true, defaultSelected:false}]}];
assert.strictEqual(context.snapshotUpdateBlocked(), true, "a changed select did not defer");
fields = [{classList:{contains(name){return name === "view-search";}}, value:"worker", defaultValue:""}];
assert.strictEqual(context.snapshotUpdateBlocked(), false, "a restored search filter looked like a draft");
fields = [{id:"include-older", type:"checkbox", checked:true, defaultChecked:false}];
assert.strictEqual(context.snapshotUpdateBlocked(), false, "a restored older-request filter looked like a draft");
idle();
rows = [row({}, {})];
assert.strictEqual(context.snapshotUpdateBlocked(), true, "partly chosen audit answers did not defer");
idle();
rows = [row({delivery:"sent"}, {})];
assert.strictEqual(context.snapshotUpdateBlocked(), false, "a sent audit stayed blocked");
idle();
document.activeElement = focusedButton;
assert.strictEqual(context.snapshotUpdateBlocked(), true, "a focused button without an id lost keyboard focus");
idle();
document.activeElement = refreshControl;
assert.strictEqual(context.snapshotUpdateBlocked(), false, "the refresh button blocked its own update");
`
	runPageScript(t, harness, block)
}

func TestPageScriptDeferredSnapshotWaitsForIdle(t *testing.T) {
	block := pageScriptBlock(t, "  var ownerOverlayCleared = false;", "  refreshButtons.forEach(function (button) { button.addEventListener")
	harness := `
const vm = require("vm");
const assert = require("assert");
let generation = 1, hidden = false, rows = [], fields = [], onPage = null, holdPage = null;
let now = 10000, publicationSources = [];
function row(dataset) {return {dataset, querySelector(){return null;}};}
const focusedControl = {closest(selector){return selector === "main#content, nav.navigation" || selector.includes("input") ? this : null;}};
const applied = [], fetches = [], announcements = [];
const refresh = {textContent:"Refresh"};
const ownerSection = {textContent:""};
function model(n) {
  return {generation:n, generated_at:"2026-12-17T08:00:0" + n + "Z", published_at:"2026-12-17T08:00:0" + n + "Z", confirmed_at:null,
    overlay_revision:"overlay-1", answer_hold_ms:15000, stale:false, published_age_seconds:0, sources:publicationSources};
}
const document = {
  get hidden(){return hidden;}, title:"demo", activeElement:null, body:{dataset:{answerHoldMs:"15000"}},
  querySelector(){return null;},
  querySelectorAll(selector){
    if (selector.includes("[data-question]")) return rows;
    if (selector === "input, textarea, select") return fields;
    return [];
  },
  getElementById(id){return id === "view-instructions" ? ownerSection : null;}
};
const context = {
  document,
  window:{amqInboxKeys:{pending(){return false;}}, getSelection(){return {isCollapsed:true};}, setTimeout(){return 1;}},
  Date:{now(){return now;}}, Promise, JSON, Number, Error,
  snapshot:model(0), refreshButtons:[refresh], stateError(){}, stateText(){},
  snapshotVisibleContentChanged(){return true;}, say(text){announcements.push(text);},
  fetch(url){
    assert.strictEqual(url, "pane.json"); fetches.push(url);
    return Promise.resolve({ok:true, json(){return Promise.resolve(model(generation));}});
  },
  freshPage(pageModel){
    fetches.push("");
    if (onPage) {onPage(); onPage = null;}
    if (holdPage) return holdPage;
    return Promise.resolve({model:pageModel, document:{title:"generation " + pageModel.generation}, views:[]});
  },
  applyFreshPage(page){applied.push(page.model.generation); context.snapshot = page.model; document.title = page.document.title;}
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
const tick = () => new Promise(resolve => setTimeout(resolve, 0));
(async function(){
  hidden = true; generation = 2;
  await context.check(true);
  assert.deepStrictEqual(applied, [], "a hidden tab applied a snapshot");
  assert.deepStrictEqual(fetches, ["pane.json"], "a deferred update fetched the HTML page");
  assert.strictEqual(refresh.textContent, "Update");
  generation = 3;
  await context.check(true);
  hidden = false;
  await context.resumeSnapshotUpdate();
  assert.deepStrictEqual(applied, [3], "visibility did not apply only the newest snapshot");
  assert.strictEqual(refresh.textContent, "Refresh");

  generation = 4;
  fields = [{type:"text", value:"typed draft", defaultValue:""}];
  await context.check(true);
  assert.deepStrictEqual(applied, [3], "typed input was replaced");
  await context.check(false);
  assert.deepStrictEqual(applied, [3, 4], "a manual update refused a typed draft");
  fields = [];

  generation = 5;
  document.activeElement = focusedControl;
  await context.check(false);
  assert.deepStrictEqual(applied, [3, 4, 5], "a manual update refused a focused text control");
  document.activeElement = null;

  generation = 6;
  onPage = () => {rows = [row({delivery:"sending"})];};
  await context.check(true);
  assert.deepStrictEqual(applied, [3, 4, 5], "an action started during the HTML read was replaced");
  rows = [];
  await context.resumeSnapshotUpdate();
  assert.deepStrictEqual(applied, [3, 4, 5, 6], "the completed action did not resume the update");

  generation = 7;
  let releasePage;
  holdPage = new Promise(resolve => {releasePage = resolve;});
  const oldCheck = context.check(true);
  await tick();
  generation = 8;
  await context.check(true);
  holdPage = null;
  releasePage({model:model(7), document:{title:"generation 7"}, views:[]});
  await oldCheck; await tick(); await tick();
  assert.deepStrictEqual(applied, [3, 4, 5, 6, 8], "an older in-flight page was applied after a newer check");

  generation = 9;
  document.activeElement = focusedControl;
  holdPage = new Promise(resolve => {releasePage = resolve;});
  const manualCheck = context.check(false);
  await tick();
  generation = 10;
  await context.check(true);
  holdPage = null;
  releasePage({model:model(9), document:{title:"generation 9"}, views:[]});
  await manualCheck; await tick(); await tick();
  assert.deepStrictEqual(applied, [3, 4, 5, 6, 8, 10], "an automatic check dropped the manual update path");
  document.activeElement = null;

  generation = 11; now = 20000;
  await context.check(true);
  assert.strictEqual(announcements.length, 1, "visible updates announced more than once per minute");
  generation = 12; now = 70000;
  await context.check(true);
  assert.strictEqual(announcements.length, 2, "a visible update was not announced after the quiet minute");

  generation = 13;
  fields = [{type:"text", value:"typed draft", defaultValue:""}];
  await context.check(true);
  assert.strictEqual(refresh.textContent, "Update");
  fields = [];
  generation = 14;
  publicationSources = [{name:"board-state", status:"degraded", detail:"owner state unavailable"}];
  await context.resumeSnapshotUpdate();
  assert.strictEqual(refresh.textContent, "Refresh", "a degraded publication kept the deferred label");
  const degradedReads = fetches.length;
  for (let i = 0; i < 5; i++) {await context.resumeSnapshotUpdate();}
  assert.strictEqual(fetches.length, degradedReads, "a cleared deferral kept re-reading the publication");

  publicationSources = [];
  generation = 11;
  const beforeOlder = fetches.length;
  await context.check(true);
  assert.deepStrictEqual(applied, [3, 4, 5, 6, 8, 10, 11, 12], "a late older publication replaced the newer page");
  assert.strictEqual(fetches.length, beforeOlder + 1, "an older publication fetched the HTML page");
})().catch(function(error){console.error(error.stack); process.exitCode = 1;});
`
	runPageScript(t, harness, block)
}

func TestPageScriptSnapshotScrollAnchor(t *testing.T) {
	block := pageScriptBlock(t, "  function captureSnapshotScrollAnchor() {", "  var ownerOverlayCleared = false;")
	harness := `
const vm = require("vm");
const assert = require("assert");
const oldAnchor = {id:"stable-row", offsetTop:220, getBoundingClientRect(){return {top:-20};}};
const newAnchor = {id:"stable-row", offsetTop:270, getBoundingClientRect(){return {top:30};}};
function serverNode(value) {return {value, isEqualNode(other){return other.value === this.value;}};}
const visible = {dataset:{view:"inbox"}, textContent:"script changed", querySelectorAll(){return [currentAnchor];}};
let currentAnchor = oldAnchor;
const scrolls = [];
const context = {
  document:{
    title:"demo",
    querySelector(selector){return selector === ".view:not([hidden])" ? visible : null;},
    querySelectorAll(selector){return selector === ".view:not([hidden]) [id]" ? [currentAnchor] : [];},
    getElementById(id){return id === currentAnchor.id ? currentAnchor : null;}
  },
  window:{scrollX:12, scrollY:240, pageXOffset:12, pageYOffset:240,
    scrollTo(x, y){scrolls.push([x, y]); this.scrollY = y;}},
  serverViews:{inbox:serverNode("current")}, setTimeout(fn){fn();}
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
const anchor = context.captureSnapshotScrollAnchor();
assert.strictEqual(anchor.id, "stable-row");
assert.strictEqual(anchor.top, -20);
currentAnchor = newAnchor;
context.restoreSnapshotScrollAnchor(anchor);
assert.deepStrictEqual(scrolls[scrolls.length - 1], [12, 290], "the stable row moved relative to the viewport");
const sameVisible = {dataset:{view:"inbox"}, value:"current"};
const changedVisible = {dataset:{view:"inbox"}, value:"new"};
const hiddenChanged = {dataset:{view:"cost"}, value:"new hidden content"};
assert.strictEqual(context.snapshotVisibleContentChanged({document:{title:"demo"}, views:[sameVisible, hiddenChanged]}), false, "a hidden-only change would announce");
assert.strictEqual(context.snapshotVisibleContentChanged({document:{title:"demo"}, views:[changedVisible]}), true, "a visible change would not announce");
`
	runPageScript(t, harness, block)
}

// #2643: a hot-reloaded display title and default appearance must reach an
// already-open page. A saved browser Appearance choice still wins.
func TestPageScriptReplacementAppliesDisplayConfiguration(t *testing.T) {
	block := pageScriptBlock(t, "  function applyFreshPage(page) {", "  function captureSnapshotScrollAnchor()")
	harness := `
const vm = require("vm");
const assert = require("assert");
let savedAppearance = null;
const themes = [];
const currentProjects = [{textContent:"Old board"}, {textContent:"Old board"}];
const nextProjects = [{textContent:"New board"}, {textContent:"New board"}];
const appearance = {value:"light"};
const currentContent = {querySelector(){return null;}};
const nextContent = {querySelector(){return null;}};
const currentView = {replaceWith(){}};
const nextView = {dataset:{view:"flow"}, cloneNode(){return this;}, querySelectorAll(){return [];}};
const time = {dateTime:"2026-12-17T10:01:00Z", dataset:{}, replaceWith(){}};
const nextDocument = {
  body:{dataset:{defaultView:"flow", appearance:"dark"}},
  querySelector(selector){
    if (selector === ".mast-gen time") return time;
    return null;
  },
  querySelectorAll(selector){return selector === ".project" ? nextProjects.slice() : [];},
  getElementById(id){return id === "content" ? nextContent : {replaceWith(){}};}
};
const context = {
  document:{
    body:{dataset:{appearance:"light"}},
    querySelector(){return null;},
    querySelectorAll(selector){
      if (selector === "main#content > section.view") return [currentView];
      if (selector === ".project") return currentProjects.slice();
      return [];
    },
    getElementById(id){if (id === "appearance") return appearance; if (id === "content") return currentContent; return {replaceWith(){}};}
  },
  window:{localStorage:{getItem(){return savedAppearance;}, setItem(){}}, setTimeout(fn){fn();}},
  applyTheme(value){themes.push(value); appearance.value = value;},
  writeAuthority:null, writeToken:"", snapshot:{}, saved:{}, current:"flow", serverViews:{},
  captureSnapshotScrollAnchor(){return {x:0,y:0,id:""};}, restoreSnapshotScrollAnchor(){},
  save(){}, restoreOrderControls(){}, restoreReplacedControls(){}, restoreReplacedInbox(){}, captureAnswerDeliveries(){return new Map();}, restoreContentState(){}, syncOwnerNoticeButton(){}, notifyOwnerItems(){}, tick(){}, stateError(){}, stateText(){},
  attachableTasks:new Map(), taskLabels:new Map(), addTask(){}, publishedAt:0, confirmedAt:0,
  staleNode:null, freshnessNode:null, freshnessWindow:1800, timeNode:null, secondary:null
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
function refresh() {
  context.applyFreshPage({document:nextDocument, model:{generation:2, catalogue:[]}, views:[nextView]});
}
refresh();
assert.strictEqual(context.document.body.dataset.appearance, "dark", "the new default did not reach the open page");
assert.deepStrictEqual(themes, ["dark"], "the configured appearance was not applied");
assert.strictEqual(appearance.value, "dark", "the Appearance control kept the old default");
assert.deepStrictEqual(currentProjects.map(function(project){return project.textContent;}), ["New board", "New board"], "the visible project title did not reload");
savedAppearance = "light";
refresh();
assert.deepStrictEqual(themes, ["dark"], "a saved browser choice did not win after config reload");
assert.strictEqual(appearance.value, "dark", "the Appearance control still shows the saved choice");
delete nextDocument.querySelectorAll;
refresh();
assert.strictEqual(context.document.body.dataset.appearance, "dark", "a minimal replacement document lost the default appearance");
`
	runPageScript(t, harness, block)
}
