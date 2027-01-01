package board

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Live owner overlays clear private DOM immediately and retry until a matching page is accepted.
// Gap map v11 #3: a newer live generation used to wait for another click.
// The replacement must retain the reader's state without reloading the page.
func TestPageScriptNewerSnapshotReplacesCardsInPlace(t *testing.T) {
	section, _ := teamOrgScriptPage(t, nil, "")
	root, err := parseBoardHTML(section)
	if err != nil {
		t.Fatal(err)
	}
	chartButton := boardHTMLElement(root, "data-team-org-mode", "canvas")
	if chartButton == nil {
		t.Fatal("Teams page has no Chart button")
	}
	harness := `const vm = require("vm");
const assert = require("assert");
let stored = "", activeElement, modelElement, currentTime;
let reloads = 0, poll, holdPending = false, holdEnd, retryClick, paneGate;
const scrolls = [], statuses = [], fetches = [];
const deniedStorage = {getItem(){throw new Error("denied");}, setItem(){throw new Error("denied");}, removeItem(){throw new Error("denied");}};
function element(properties = {}) {
  return Object.assign({dataset:{}, hidden:false, textContent:"", value:"", classList:{add(){},remove(){},toggle(){}},
    setAttribute(){}, removeAttribute(){}, style:{setProperty(){}}, hasAttribute(){return false;}, getAttribute(){return null;},
    addEventListener(){}, getClientRects(){return [1];}, focus(){activeElement = this;},
    cloneNode(){return this;}, isEqualNode(other){return this === other;},
    matches(){return false;}, closest(){return null;}, querySelector(){return null;}, querySelectorAll(){return [];}}, properties);
}
function search(view) {
  return element({id:"inbox-search", view, matches(s){return s === ".view-search";},
    closest(s){return s === ".view" ? this.view : null;}});
}
function disclosure(view, id) {
  const summary = element({view, closest(s){if (s === "summary") return this; if (s === ".view") return this.view; return null;}});
  const node = element({id:id === undefined ? "record-details" : id, open:false, view, summary,
    matches(s){return s === "details" || s === ".item-details" || s === "details.item-details";},
    closest(s){return s === ".view" ? this.view : null;},
    querySelector(s){return s === "summary" ? summary : null;}});
  summary.parentElement = node;
  return node;
}
function focusedButton(view, id) {
  return element({id:id, view, closest(s){return s === ".view" ? this.view : null;}});
}
function sendForm(view, handle) {
  const text = element({value:view.title + " default"});
  const kind = element({value:"todo"});
  return element({view, dataset:{ownerSend:"", session:"", handle}, text, kind,
    querySelector(s){if (s === "[data-owner-send-text]") return text; if (s === "[data-owner-send-kind]") return kind; return null;}});
}
// inboxRow is a card with no answer bar: it keeps its result in its own
// lines, as a review audit card does.
function inboxRow(id, labels) {
  const controls = element(), copies = element();
  const result = element(), note = element();
  const buttons = (labels || ["Ship it", "Hold"]).map(label => ({dataset:{auditDisposition:label}, disabled:false, classList:{toggle(){}}, setAttribute(){}}));
  const checkButton = {dataset:{}, textContent:""};
  const check = element({hidden:true, querySelector(s){return s === "button" ? checkButton : null;}});
  return element({id:id || "question-1", dataset:{question:id || "question-1"}, staleCalls:0, copies,
    closest(s){return s === ".view" ? this.view : null;},
    querySelector(s){if (s === ".answer-controls") return controls; if (s === ".answer-result") {this.staleCalls++; return result;} if (s === ".answer-note") return note; if (s === ".check-thread") return check; return null;},
    querySelectorAll(s){if (s.includes("[data-audit-disposition]")) return buttons; if (s === "[data-terminal-fallback]") return [copies]; return [];}});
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
  // The Teams view: its owner message boxes, their disclosures and the
  // team launch rows. It has no search box; the Inbox has one.
  node = element({id:"teams", dataset:{view:"teams", writeToken:title === "Old card" ? "old-token" : "new-token"}, title,
    matches(s){return s === ".view";},
    querySelector(s){if (s === ".view:not([hidden])") return node; return null;},
    querySelectorAll(s){
      if (s === ".item-details") return [node.details, node.openDetails];
      if (s === "[data-owner-send-form]") return [node.send, node.sameSend];
      if (s === ".session-launch") return [node.launch];
      if (s === ".item-details[open]") return node.openDetails.open ? [node.openDetails] : [];
      return [];
    },
    replaceWith(next){currentViews[currentViews.indexOf(node)] = next; window.scrollY = 0;}});
  node.details = disclosure(node, node.title === "Old card" ? "record-details" : "");
  node.button = focusedButton(node, "card-action");
  node.chartButton = focusedButton(node, CHART_BUTTON_ID);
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
  node = element({id:"inbox", dataset:{view:"inbox", writeToken:"old-token"}, rows,
    matches(s){return s === ".view";},
    querySelector(s){return s === ".view-search" ? node.search : null;},
    querySelectorAll(s){if (s === "[data-question]") return rows.filter(row => row.dataset.question); return s.includes("[data-question]") ? rows : [];},
    replaceWith(next){if (activeElement && activeElement.closest && activeElement.closest(".view") === node) activeElement = document.body; currentViews[currentViews.indexOf(node)] = next; window.scrollY = 0;}});
  rows.forEach(function(row){row.view = node;});
  node.search = search(node);
  return node;
}
const inbox = inboxView([row]), nextInbox = inboxView([inboxRow("question-1"), inboxRow("question-2")]);
const thirdInbox = inboxView([toolRow("tool-old"), inboxRow("question-1", ["Different"]), inboxRow("question-2")]);
const fourthInbox = inboxView([toolRow("tool-new"), inboxRow("question-2")]);
const fifthInbox = inboxView([toolRow("tool-new-2"), inboxRow("question-2")]);
const deliveryInboxes = [8, 9, 10].map(generation => inboxView([toolRow("tool-delivery-" + generation), inboxRow("question-2")]));
currentViews.push(inbox);
newView.dataset.writeToken = "new-token";
function shownSearch() { const shown = currentViews.find(v => !v.hidden); return shown && shown.search || null; }
const currentContent = element({querySelector(s){if (s === ".view:not([hidden]) .view-search") return shownSearch(); return null;}, prepend(){}, querySelectorAll(s){if (s.includes("[data-question]")) return currentViews[1].rows; return [];}});
const nextContent = element({querySelector(){return null;}});
const nextTime = element({dateTime:"2026-12-11T12:01:00Z", dataset:{confirmed:"2026-12-11T12:01:00Z"}, replaceWith(){}});
const nextModel = {generation:2, overlay_revision:"overlay-1", answerHoldMs:20000, inbox:{get count(){return nextModel.generation === 2 ? 2 : 0;}}, published_at:"2026-12-11T12:01:00Z", confirmed_at:"2026-12-11T12:01:00Z"};
const nextDocument = {
  get title(){return nextModel.generation === 2 ? "(2) demo · AMQ" : "demo · AMQ";},
  body:{dataset:{defaultView:"teams", get answerHoldMs(){return String(nextModel.answerHoldMs);}}}, documentElement:{},
  querySelector(s){return null;},
  querySelectorAll(s){return s === "main#content > .page > section.view" ? (nextModel.generation === 2 ? [newView, nextInbox] : nextModel.generation >= 8 ? [newView, deliveryInboxes[Math.min(nextModel.generation - 8, 2)]] : nextModel.generation >= 7 ? [newView, fifthInbox] : nextModel.generation >= 5 ? [newView, fourthInbox] : [thirdView, thirdInbox]) : [];},
  getElementById(id){if (id === "live-time") return nextTime; if (id === "model") return {textContent:JSON.stringify(Object.assign({}, nextModel, {overlay_revision:pageOverlayOverride || nextModel.overlay_revision}))}; if (id === "content") return nextContent; if (id === "inbox") return currentViews[1]; return element({replaceWith(){}});}
};
const document = {
  title:"demo · AMQ",
  body:{dataset:{defaultView:"teams", answerHoldMs:"15000"}}, documentElement:{classList:{toggle(){},add(){}}, setAttribute(){}, removeAttribute(){}, style:{setProperty(){}}, hasAttribute(name){return name === "data-live";}},
  get activeElement(){return activeElement;}, set activeElement(node){activeElement = node;},
  querySelector(s){
    if (s === ".view:not([hidden]) .view-search") return shownSearch();
    if (s === ".view:not([hidden])") return currentViews.find(v => !v.hidden) || currentViews[0];
    if (s === "[data-owner-instructions]") return ownerSection;
    if (s === "[data-write-token]") return currentViews[0];
    if (s === "#refresh" || s === "#sidebar-refresh") return refresh;
    if (["#publication-warning", ".board-identity", ".header-freshness", "#site-nav", "#page-tools", ".sidebar-meta time"].includes(s)) return element({replaceWith(){}});
    return null;
  },
  querySelectorAll(s){
    if (s === ".view" || s === "main#content > .page > section.view") return currentViews;
    if (s === "#inbox [data-question]") return currentViews[1].rows.filter(row => row.dataset.question);
    if (s === "#inbox [data-question], #inbox [data-overrule]" || s === "#inbox [data-question], #inbox [data-overrule], #inbox [data-tool-approval]" || s === "#inbox [data-question], #inbox [data-overrule], #inbox [data-tool-approval], #inbox [data-dialog-item]") return currentViews[1].rows;
    if (s === ".view-search") return currentViews.map(v => v.search).filter(Boolean);
    if (s === "#refresh, #sidebar-refresh") return [refresh];
    if (s === "#live-state, #sidebar-live-state") return [liveState];
    if (s === ".item-details[open]") return [currentViews[0].details, currentViews[0].openDetails].filter(n => n.open);
    if (s === ".view:not([hidden])") return currentViews.find(v => !v.hidden) || currentViews[0];
    if (s === "[data-owner-send-form]") return [currentViews[0].send, currentViews[0].sameSend];
    if (s === ".session-launch") return [currentViews[0].launch];
    return [];
  },
  getElementById(id){
    if (id === "live-time") return currentTime;
    if (id === "live") return liveNode;
    if (id === "live-text") return liveState;
    if (id === "live-fail") return liveFail;
    if (id === "live-fail-text") return liveFailText;
    if (id === "live-fail-age") return liveFailAge;
    if (id === "content") return currentContent;
    if (id === "teams") return currentViews[0];
    if (id === "inbox") return currentViews[1];
    if (id === "inbox-search") return currentViews[1].search;
    if (id === "card-action") return currentViews[0].button;
    if (CHART_BUTTON_ID && id === CHART_BUTTON_ID) return currentViews[0].chartButton;
    if (id === "record-details") return currentViews[0].details;
    if (id === currentViews[0].openDetails.id) return currentViews[0].openDetails;
    if (id === "card-action") return currentViews[0].button;
    if (["model", "freshness-window"].includes(id)) return modelElement;
    return (currentViews[1] && currentViews[1].rows || []).find(r => r.id === id) || null;
  },
  addEventListener(name, fn){if (name === "click" && fn.toString().includes("[data-retry]")) retryClick = fn;}
};
const liveNode = element(), liveFail = element(), liveFailAge = element(), liveFailText = element();
const liveState = element();
Object.defineProperty(liveState, "textContent", {get(){return statuses[statuses.length - 1] || "";}, set(value){statuses.push(value);}});
currentTime = element({dateTime:"2026-12-11T12:00:00Z", dataset:{confirmed:"2026-12-11T12:00:00Z"}, replaceWith(next){currentTime = next;}});
modelElement = element({replaceWith(next){modelElement = next;}});
const window = {
  location:{hash:"#teams", reload(){reloads++;}},
  sessionStorage:deniedStorage, localStorage:deniedStorage,
  scrollX:12, scrollY:240, pageXOffset:12, pageYOffset:240,
  scrollTo(x, y){scrolls.push([x, y]); this.scrollX = x; this.scrollY = y;},
  setTimeout(){return 0;}, setInterval(fn, ms){if (ms === 15000) poll = fn; return 0;},
  addEventListener(name, fn){if (name === "amq-hold-end") holdEnd = fn;},
  matchMedia(){return {matches:false, addEventListener(){}};}
};
const context = {
  document, window, console, Map, WeakMap, JSON, Date, Promise, Error, history:{},
  root:{classList:{add(){}}, setAttribute(){}, removeAttribute(){}, style:{setProperty(){}}, hasAttribute(name){return name === "data-live";}},
  navigator:{onLine:true, clipboard:null},
  DOMParser:function(){this.parseFromString = function(){return nextDocument;};},
  fetch(url){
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
// The test decides when an Inbox hold is pending.
window.amqInbox.pending = function () { return holdPending; };
(async function(){
  inbox.search.value = "needle";
  activeElement = oldView.button;
  assert.strictEqual(typeof poll, "function", "live poll was not registered");
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.deepStrictEqual(fetches.slice(0, 2), ["pane.json", ""], "normal poll did not read pane.json and its page");
  assert.strictEqual(currentViews[0], newView, "newer generation did not replace the card: " + liveFailText.textContent);
  assert.strictEqual(document.title, "(2) demo · AMQ", "live title did not gain the Inbox count");
  assert.strictEqual(nextInbox.search.value, "needle", "search was not restored");
  assert.strictEqual(newView.openDetails.open, true, "open disclosure was closed");
  assert.strictEqual(activeElement, newView.button, "ordinary focused button was not restored");
  assert.strictEqual(document.body.dataset.answerHoldMs, "20000", "the open page kept the old answer hold");
  activeElement = newView.details.summary;
  nextModel.generation = 3;
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(currentViews[0], thirdView, "second generation did not replace the card");
  assert.strictEqual(document.title, "demo · AMQ", "live title retained a zero Inbox count");
  assert.strictEqual(activeElement, currentViews[0].details.summary, "focused summary was not restored");
  activeElement = newView.details.summary;
  newView.openDetails.open = false;
  newView.details.open = false;
  currentViews[currentViews.indexOf(thirdView)] = newView;
  nextModel.generation = 4;
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(activeElement, thirdView.details.summary, "a summary without an id did not keep its focus by position");
  assert.strictEqual(window.scrollY, 240, "pre-swap scroll was overwritten by selectView");
  assert.deepStrictEqual(scrolls[scrolls.length - 1], [12, 240], "scroll was not restored");
  assert.strictEqual(reloads, 0, "the update reloaded the page");
  assert.strictEqual(newView.launch.launchBound, 1, "first replacement launch control was not bound");
  assert.strictEqual(thirdView.launch.launchBound, 2, "second replacement launch control was not rebound");
  // The stale check clears the status line of each replaced row once.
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
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "an overlay-only change did not refresh the open tab");
  before = fetches.length;
  nextModel.overlay_revision = "overlay-degraded";
  nextModel.sources = [{name:"board-state", status:"degraded", detail:"owner state unavailable"}];
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "a degraded overlay did not replace the old rows");
  // Review finding: the footer sent the owner to Health for the reason, but
  // the open page keeps its old snapshot, so Health did not hold it. The
  // footer gives the board's public reason itself, as main did.
  assert.strictEqual(liveFail.hidden, false, "the degraded state was not restored");
  assert.strictEqual(liveFailText.textContent, "Could not load new data. owner state unavailable", "the footer did not give the reason the board published");
  before = fetches.length;
  nextModel.overlay_revision = "overlay-1";
  nextModel.sources = [];
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "overlay recovery did not refresh the open tab");
  before = fetches.length;
  await retryClick({target:{closest(){return {};}}});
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
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "failed HTML revision was accepted prematurely");
  assert.strictEqual(ownerSection.innerHTML.includes("private owner words"), false, "retry retained private DOM");
  failPage = false;
  before = fetches.length;
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "HTML recovery did not refresh");
  before = fetches.length;
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 1, "recovered revision was not retained");
  ownerSection.innerHTML = "private owner words";
  nextModel.overlay_revision = "overlay-mismatch";
  pageOverlayOverride = "wrong-overlay";
  before = fetches.length;
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "mismatched HTML was not attempted");
  assert.strictEqual(ownerSection.innerHTML.includes("private owner words"), false, "mismatched HTML retained private DOM");
  before = fetches.length;
  ownerSection.innerHTML = "private owner words";
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "mismatched HTML revision was accepted prematurely");
  pageOverlayOverride = "";
  before = fetches.length;
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "matched HTML recovery did not refresh");
  ownerSection.innerHTML = "private owner words";
  nextModel.overlay_revision = "overlay-transient";
  pageOverlayOverride = "wrong-overlay";
  before = fetches.length;
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, before + 2, "transient overlay mismatch was not attempted");
  nextModel.overlay_revision = "overlay-mismatch";
  pageOverlayOverride = "";
  before = fetches.length;
  await retryClick({target:{closest(){return {};}}});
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
  await retryClick({target:{closest(){return {};}}}); await tick0();
  assert.strictEqual(fetches.length - p0, 1, "retried overlay revision was not accepted");
  let deliveryBase = fetches.length;
  holdPending = true;
  ownerSection.innerHTML = "private owner words";
  nextModel.overlay_revision = "overlay-during-hold";
  await retryClick({target:{closest(){return {};}}});
  assert.strictEqual(fetches.length, deliveryBase + 1, "a pending answer hold skipped the overlay poll");
  assert.strictEqual(currentViews[1], thirdInbox, "a pending answer hold replaced its card");
  assert.strictEqual(ownerSection.innerHTML.includes("private owner words"), false, "a pending answer hold kept invalidated private DOM");
  deliveryBase += 1;
  await retryClick({target:{closest(){return {};}}});
  assert.strictEqual(fetches.length, deliveryBase + 1, "Try again did not run its normal check during a pending answer hold");
  assert.strictEqual(statuses[statuses.length - 1], "Paused · the next update waits while you work", "the pending update state was not visible");
  deliveryBase += 1;
  holdPending = false;
  await holdEnd();
  deliveryBase += 1;
  assert.strictEqual(fetches.length, deliveryBase + 1, "the last hold end did not resume polling");
  nextModel.answerHoldMs = 25000;
  await retryClick({target:{closest(){return {};}}});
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
  activeElement = thirdInbox.rows[1];
  nextModel.generation = 6;
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(currentViews[1], fourthInbox, "the settled card was not removed");
  assert.strictEqual(activeElement, fourthInbox.rows[1], "focus stayed on the removed answered card");
  assert.strictEqual(fetches.length, deliveryBase + 7, "the settled-card update did not finish");
  nextModel.generation = 7;
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(fetches.length, deliveryBase + 9, "the next update did not finish");
  for (const [index, state] of ["sending", "sent", "unconfirmed"].entries()) {
    const before = currentViews[1].rows[1];
    activeElement = before;
    before.dataset.delivery = state;
    before.querySelector(".answer-result").textContent = state + " result";
    before.querySelector(".answer-note").textContent = state + " note";
    if (state === "unconfirmed") {
      const check = before.querySelector(".check-thread");
      check.hidden = false;
      check.textContent = "unconfirmed thread instruction";
    }
    nextModel.generation = 8 + index;
    await retryClick({target:{closest(){return {};}}});
    await new Promise(function(resolve){setTimeout(resolve, 0);});
    assert.strictEqual(currentViews[1], deliveryInboxes[index], state + " replacement failed: " + statuses[statuses.length - 1]);
    const restored = deliveryInboxes[index].rows[1];
    assert.strictEqual(restored.dataset.delivery, state, state + " state was lost on replacement");
    assert.strictEqual(restored.querySelector(".answer-result").textContent, state + " result", state + " result was lost");
    assert.strictEqual(restored.querySelector(".answer-note").textContent, state + " note", state + " note was lost");
    assert.ok(restored.querySelectorAll("[data-audit-disposition]").every(button => button.disabled), state + " controls were re-enabled");
    // The live page hides the plain fallback beside working answer boxes.
    assert.strictEqual(restored.copies.hidden, true, state + " card kept its fallback beside working answer boxes");
    if (state === "unconfirmed") {
      const check = restored.querySelector(".check-thread");
      assert.strictEqual(check.hidden, false, "unconfirmed thread instruction was lost");
      assert.strictEqual(check.textContent, "unconfirmed thread instruction", "unconfirmed instruction text was lost");
    }
    assert.strictEqual(fetches.length, deliveryBase + 11 + index * 2, state + " replacement did not finish");
  }
  // The Teams Chart button keeps focus by its rendered, stable id.
  currentViews[0] = oldView;
  activeElement = oldView.chartButton;
  nextModel.generation++;
  await retryClick({target:{closest(){return {};}}});
  await new Promise(function(resolve){setTimeout(resolve, 0);});
  assert.strictEqual(activeElement, currentViews[0].chartButton, "Chart button lost focus through a live replacement");
})().catch(function(error){console.error(error.stack); process.exitCode = 1;});
`
	harness = strings.ReplaceAll(harness, "CHART_BUTTON_ID", strconv.Quote(chartButton.attr("id")))
	runPageScript(t, harness, assetText(t, "inbox.js")+"\n"+assetText(t, "page.js"))
}

// A replacement must not turn an indeterminate dispatch into a new action ID.
// Only a form for the same action, item, session, and expected assignment is
// kept. Instruction forms sit on the Rules page.
func TestPageScriptReplacementRetainsExactDispatchAttempt(t *testing.T) {
	block := pageScriptBlock(t, "  function applyFreshPage(page) {", "  function captureSnapshotScrollAnchor()")
	harness := `
const vm = require("vm");
const assert = require("assert");
const oldForm = {dataset:{dispatchForm:"instruction.done", item:"rule-1", expect:"version-1", actionId:"A-01234567-abcdef012345", draft:"saved-signature"}};
const nextForm = {dataset:{dispatchForm:"instruction.done", item:"rule-1", expect:"version-1"}, replaceWith(node){this.replacement = node;}};
const oldView = {id:"rules", dataset:{view:"rules"}, replaceWith(){}};
const nextView = {id:"rules", dataset:{view:"rules"}, cloneNode(){return this;}, querySelectorAll(selector){return selector === "[data-dispatch-form]" ? [nextForm] : [];}};
const time = {dateTime:"2026-12-11T12:01:00Z", dataset:{confirmed:"2026-12-11T12:01:00Z"}, replaceWith(){}};
const nextDocument = {
  body:{dataset:{defaultView:"inbox"}},
  querySelector(){return null;},
  getElementById(id){if (id === "live-time") return time; return id === "content" ? {querySelector(){return null;}} : {replaceWith(){}};}
};
const currentContent = {querySelector(){return null;}};
const context = {
  document:{
    body:{dataset:{}},
    querySelector(){return null;},
    querySelectorAll(selector){
      if (selector === "main#content > .page > section.view") return [oldView];
      if (selector === "[data-dispatch-form]") return [oldForm];
      return [];
    },
    getElementById(id){if (id === "live-time") return time; return id === "content" ? currentContent : {replaceWith(){}};}
  },
  window:{sessionStorage:{getItem(){return JSON.stringify({view:"rules", focus:"", focusView:"", scroll:{x:12,y:240}});}, setItem(){}}, localStorage:{getItem(){return null;}, setItem(){}}, setTimeout(fn){fn();}},
  pageViews:"main#content > .page > section.view",
  writeAuthority:null, writeToken:"", snapshot:{}, saved:{}, current:"rules", storageKey:"test", serverViews:{},
  captureSnapshotScrollAnchor(){return {x:12,y:240,id:""};}, restoreSnapshotScrollAnchor(){},
  save(){}, restoreReplacedControls(){}, restoreReplacedInbox(){}, captureInbox(){return null;},
  restoreContentState(){},
  syncOwnerNoticeButton(){}, notifyOwnerItems(){}, tick(){}, stateError(){}, stateText(){},
  dispatchKey(form){return [form.dataset.dispatchForm, form.dataset.item, form.dataset.expect || ""].join("\u0000");},
  publishedAt:0, confirmedAt:0,
  staleNode:null, freshnessNode:null, freshnessWindow:1800, timeNode:null
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
context.applyFreshPage({document:nextDocument, model:{generation:2}, views:[nextView]});
assert.strictEqual(nextForm.replacement, oldForm, "the exact live dispatch form was not retained");
assert.strictEqual(oldForm.dataset.actionId, "A-01234567-abcdef012345");
assert.strictEqual(oldForm.dataset.draft, "saved-signature");
nextForm.replacement = null;
nextForm.dataset.expect = "version-2";
context.applyFreshPage({document:nextDocument, model:{generation:3}, views:[nextView]});
assert.strictEqual(nextForm.replacement, null, "a changed rule version retained an obsolete retry form");
`
	runPageScript(t, harness, block)
}

func TestPageScriptSnapshotUpdateInteractionGuard(t *testing.T) {
	// A typed search or the Inbox route's section choice never reads as an
	// unsent draft that stops live updates. The section choice is a row of
	// chips, so the search boxes are the fields left. Every such field in the
	// served page carries data-view-state, which the draft check skips.
	var page strings.Builder
	if err := WriteHTML(&page, Model{Config: DefaultConfig()}, ""); err != nil {
		t.Fatal(err)
	}
	viewState := 0
	for _, tag := range regexp.MustCompile(`<(?:input|select)\b[^>]*>`).FindAllString(page.String(), -1) {
		if strings.Contains(tag, "view-search") {
			viewState++
			if !strings.Contains(tag, " data-view-state") {
				t.Errorf("view state field reads as a draft: %s", tag)
			}
		}
	}
	if viewState < 1 {
		t.Errorf("found %d view state fields, want at least the Inbox search", viewState)
	}
	block := pageScriptBlock(t, "  function snapshotOwnerActionPending() {", "  function scheduleSnapshotResume()")
	harness := `
const vm = require("vm");
const assert = require("assert");
let rows = [], fields = [], opened = null, busy = null, held = false;
let hidden = false, selection = {isCollapsed:true}, now = 10000;
function row(dataset, audit) {return {dataset, querySelector(){return audit || null;}};}
const control = {closest(selector){return selector === "main#content, #sidebar" || selector.includes("input") ? this : null;}};
const focusedButton = {id:"", closest(selector){return selector === "main#content, #sidebar" ? this : null;}};
const retryControl = {closest(){return null;}};
const document = {
  get hidden(){return hidden;}, activeElement:null,
  querySelector(selector){
    if (selector === "dialog[open]") return opened;
    if (selector.includes("aria-busy")) return busy;
    return null;
  },
  querySelectorAll(selector){
    if (selector.includes("[data-question]")) return rows;
    if (selector === "input, textarea, select") return fields.map(field => Object.assign({hasAttribute(){return false;}}, field));
    return [];
  }
};
const context = {
  document,
  window:{amqInbox:{pending(){return held;}}, getSelection(){return selection;}},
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
fields = [{readOnly:true, value:"generated command", defaultValue:""}];
assert.strictEqual(context.snapshotUpdateBlocked(), false, "a readonly copy command looked like a draft");
fields = [{tagName:"SELECT", selectedIndex:0, options:[{selected:true, defaultSelected:false}]}];
assert.strictEqual(context.snapshotUpdateBlocked(), false, "an untouched select looked dirty");
fields = [{tagName:"SELECT", selectedIndex:1, options:[{selected:false, defaultSelected:false}, {selected:true, defaultSelected:false}]}];
assert.strictEqual(context.snapshotUpdateBlocked(), true, "a changed select did not defer");
const viewState = name => name === "data-view-state";
fields = [{hasAttribute:viewState, value:"worker", defaultValue:""}];
assert.strictEqual(context.snapshotUpdateBlocked(), false, "a restored search filter looked like a draft");
fields = [{hasAttribute:viewState, tagName:"SELECT", selectedIndex:1, options:[{selected:false, defaultSelected:true}, {selected:true, defaultSelected:false}]}];
assert.strictEqual(context.snapshotUpdateBlocked(), false, "the Inbox route's own section choice looked like a draft");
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
document.activeElement = retryControl;
assert.strictEqual(context.snapshotUpdateBlocked(), false, "Try again blocked its own update");
`
	runPageScript(t, harness, block)
}

func TestPageScriptDeferredSnapshotWaitsForIdle(t *testing.T) {
	block := pageScriptBlock(t, "  var ownerOverlayCleared = false;", "  [\"pointerdown\", \"pointermove\"")
	harness := `
const vm = require("vm");
const assert = require("assert");
let generation = 1, hidden = false, rows = [], fields = [], onPage = null, holdPage = null;
let now = 10000, publicationSources = [];
function row(dataset) {return {dataset, querySelector(){return null;}};}
const focusedControl = {closest(selector){return selector === "main#content, #sidebar" || selector.includes("input") ? this : null;}};
const applied = [], fetches = [], announcements = [];
const ownerSection = {textContent:""};
function model(n) {
  return {generation:n, generated_at:"2026-12-17T08:00:0" + n + "Z", published_at:"2026-12-17T08:00:0" + n + "Z", confirmed_at:null,
    overlay_revision:"overlay-1", answer_hold_ms:15000, stale:false, published_age_seconds:0, sources:publicationSources};
}
const document = {
  get hidden(){return hidden;}, title:"demo", activeElement:null, body:{dataset:{answerHoldMs:"15000"}},
  querySelector(selector){return selector === "[data-owner-instructions]" ? ownerSection : null;},
  querySelectorAll(selector){
    if (selector.includes("[data-question]")) return rows;
    if (selector === "input, textarea, select") return fields.map(field => Object.assign({hasAttribute(){return false;}}, field));
    return [];
  },
  getElementById(){return null;}, addEventListener(){}
};
const context = {
  document,
  window:{amqInbox:{pending(){return false;}}, getSelection(){return {isCollapsed:true};}, setTimeout(){return 1;}},
  Date:{now(){return now;}}, Promise, JSON, Number, Error,
  snapshot:model(0), collectorFailReason:"", liveWaiting:false, syncLiveStatus(){}, stateError(){}, stateText(){},
  liveFailure(kind){return new Error(kind);}, responseFailure(){return new Error("status");}, networkFailure(){throw new Error("network");},
  snapshotVisibleContentChanged(){return true;}, say(text){announcements.push(text);},
  collectorReason(model){const source = ((model && model.sources) || []).find(source => source.name === "board-collector" && source.status === "degraded"); return source ? source.detail : "";},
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
  assert.strictEqual(context.liveWaiting, true);
  generation = 3;
  await context.check(true);
  hidden = false;
  await context.resumeSnapshotUpdate();
  assert.deepStrictEqual(applied, [3], "visibility did not apply only the newest snapshot");
  assert.strictEqual(context.liveWaiting, false);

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
  assert.strictEqual(context.liveWaiting, true);
  fields = [];
  generation = 14;
  publicationSources = [{name:"board-state", status:"degraded", detail:"owner state unavailable"}];
  await context.resumeSnapshotUpdate();
  assert.strictEqual(context.liveWaiting, false, "a degraded publication kept the deferred label");
  const degradedReads = fetches.length;
  for (let i = 0; i < 5; i++) {await context.resumeSnapshotUpdate();}
  assert.strictEqual(fetches.length, degradedReads, "a cleared deferral kept re-reading the publication");

  publicationSources = [];
  generation = 11;
  const beforeOlder = fetches.length;
  await context.check(true);
  assert.deepStrictEqual(applied, [3, 4, 5, 6, 8, 10, 11, 12], "a late older publication replaced the newer page");
  assert.strictEqual(fetches.length, beforeOlder + 1, "an older publication fetched the HTML page");

  generation = 15;
  publicationSources = [{name:"board-collector", status:"degraded", detail:"collector stopped"}];
  await context.check(true);
  assert.strictEqual(context.collectorFailReason, "collector stopped", "polling missed the collector failure");
  publicationSources = [];
  generation = 16;
  await context.check(true);
  assert.strictEqual(context.collectorFailReason, "", "polling kept a recovered collector failure");
})().catch(function(error){console.error(error.stack); process.exitCode = 1;});
`
	runPageScript(t, harness, block)
}

// Review finding: collector state can change without a new publication generation, and a deferred update compared the footer reason with itself.
func TestPageScriptDeferredSnapshotCollectorChange(t *testing.T) {
	block := pageScriptBlock(t, "  var ownerOverlayCleared = false;", "  [\"pointerdown\", \"pointermove\"")
	tests := []struct {
		name           string
		initialSources string
		nextSources    string
	}{
		{name: "failure", initialSources: `[]`, nextSources: `[{name:"board-collector", status:"degraded", detail:"collector stopped"}]`},
		{name: "recovery", initialSources: `[{name:"board-collector", status:"degraded", detail:"collector stopped"}]`, nextSources: `[]`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			harness := strings.NewReplacer(
				"INITIAL_SOURCES", test.initialSources,
				"NEXT_SOURCES", test.nextSources,
			).Replace(`
const vm = require("vm");
const assert = require("assert");
const initialSources = INITIAL_SOURCES;
const nextSources = NEXT_SOURCES;
const applied = [];
let hidden = false;
function model(sources) {
  return {generation:16, generated_at:"2026-12-17T08:00:16Z", published_at:"2026-12-17T08:00:16Z", confirmed_at:null,
    overlay_revision:"overlay-1", answer_hold_ms:15000, stale:false, published_age_seconds:0, sources};
}
const document = {
  get hidden(){return hidden;}, title:"demo", activeElement:null, body:{dataset:{answerHoldMs:"15000"}},
  querySelector(){return null;}, querySelectorAll(){return [];}, getElementById(){return null;}, addEventListener(){}
};
const context = {
  document,
  window:{amqInbox:{pending(){return false;}}, getSelection(){return {isCollapsed:true};}, setTimeout(){return 1;}},
  Date:{now(){return 10000;}}, Promise, JSON, Number, Error,
  snapshot:model(initialSources), liveWaiting:false, syncLiveStatus(){}, stateError(){}, stateText(){},
  liveFailure(kind){return new Error(kind);}, responseFailure(){return new Error("status");}, networkFailure(){throw new Error("network");},
  snapshotVisibleContentChanged(){return false;}, say(){},
  collectorReason(model){const source = ((model && model.sources) || []).find(source => source.name === "board-collector" && source.status === "degraded"); return source ? source.detail : "";},
  fetch(){return Promise.resolve({ok:true, json(){return Promise.resolve(model(nextSources));}});},
  freshPage(pageModel){return Promise.resolve({model:pageModel, document:{title:"demo"}, views:[]});},
  applyFreshPage(page){applied.push(page.model); context.snapshot = page.model;}
};
context.collectorFailReason = initialSources.length ? initialSources[0].detail : "";
vm.createContext(context);
vm.runInContext(SOURCE, context);
(async function(){
  hidden = true;
  await context.check(true);
  await context.check(true);
  assert.deepStrictEqual(applied, [], "a hidden tab applied a snapshot");
  hidden = false;
  await context.resumeSnapshotUpdate();
  assert.strictEqual(applied.length, 1, "the deferred collector change was not applied");
  assert.strictEqual(applied[0].sources, nextSources, "the applied page kept the old collector state");
})().catch(function(error){console.error(error.stack); process.exitCode = 1;});
`)
			runPageScript(t, harness, block)
		})
	}
}

func TestPageScriptCollectorReasonTracksAppliedPage(t *testing.T) {
	block := pageScriptBlock(t, "  var ownerOverlayCleared = false;", "  [\"pointerdown\", \"pointermove\"")
	published := time.Date(2026, 12, 17, 8, 0, 16, 0, time.UTC)
	pageJSON, err := json.Marshal(buildPageModel(Model{GeneratedAt: published, PublishedAt: published, Generation: 16, OverlayRevision: "overlay-1"}))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name           string
		initialSources string
		nextSources    string
	}{
		// Review finding: a steady collector failure must not replace the page on every poll.
		{name: "steady failure", initialSources: `[]`, nextSources: `[{name:"board-collector", status:"degraded", detail:"collector stopped"}]`},
		// Review finding: collector recovery at one generation must replace the old Health view.
		{name: "recovery", initialSources: `[{name:"board-collector", status:"degraded", detail:"collector stopped"}]`, nextSources: `[]`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			harness := strings.NewReplacer(
				"PAGE_MODEL", string(pageJSON),
				"INITIAL_SOURCES", test.initialSources,
				"NEXT_SOURCES", test.nextSources,
			).Replace(`
const vm = require("vm");
const assert = require("assert");
const initialSources = INITIAL_SOURCES;
const nextSources = NEXT_SOURCES;
const snapshot = PAGE_MODEL;
const freshModel = PAGE_MODEL;
const applied = [];
let health = initialSources.length ? initialSources[0].detail : "";
function model(sources) {
  return {generation:16, generated_at:"2026-12-17T08:00:16Z", published_at:"2026-12-17T08:00:16Z", confirmed_at:null,
    overlay_revision:"overlay-1", answer_hold_ms:15000, stale:false, published_age_seconds:0, sources};
}
const document = {
  hidden:false, title:"demo", activeElement:null, body:{dataset:{answerHoldMs:"15000"}},
  querySelector(){return null;}, querySelectorAll(){return [];}, getElementById(){return null;}, addEventListener(){}
};
const context = {
  document,
  window:{amqInbox:{pending(){return false;}}, getSelection(){return {isCollapsed:true};}, setTimeout(){return 1;}},
  Date:{now(){return 10000;}}, Promise, JSON, Number, Error,
  snapshot, liveWaiting:false, syncLiveStatus(){}, stateError(){}, stateText(){},
  liveFailure(kind){return new Error(kind);}, responseFailure(){return new Error("status");}, networkFailure(){throw new Error("network");},
  snapshotVisibleContentChanged(){return false;}, say(){},
  collectorReason(model){const source = ((model && model.sources) || []).find(source => source.name === "board-collector" && source.status === "degraded"); return source ? source.detail : "";},
  fetch(){return Promise.resolve({ok:true, json(){return Promise.resolve(model(nextSources));}});},
  freshPage(){return Promise.resolve({model:freshModel, document:{title:"demo"}, health:nextSources.length ? nextSources[0].detail : "", views:[]});},
  applyFreshPage(page){applied.push(page.model); context.snapshot = page.model; health = page.health;}
};
context.collectorFailReason = initialSources.length ? initialSources[0].detail : "";
vm.createContext(context);
vm.runInContext(SOURCE, context);
(async function(){
  for (let i = 0; i < 3; i++) {await context.check(true);}
  assert.strictEqual(health, nextSources.length ? nextSources[0].detail : "", "Health kept the old collector state");
  assert.strictEqual(applied.length, 1, "three polls at one generation did not apply the page exactly once");
})().catch(function(error){console.error(error.stack); process.exitCode = 1;});
`)
			runPageScript(t, harness, block)
		})
	}
}

func TestPageScriptSnapshotScrollAnchor(t *testing.T) {
	block := pageScriptBlock(t, "  function captureSnapshotScrollAnchor() {", "  var ownerOverlayCleared = false;")
	harness := `
const vm = require("vm");
const assert = require("assert");
const oldAnchor = {id:"stable-row", offsetTop:220, getBoundingClientRect(){return {top:-20};}, closest(){return null;}};
const newAnchor = {id:"stable-row", offsetTop:270, getBoundingClientRect(){return {top:30};}, closest(){return null;}};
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
const chartAnchor = {id:"chart-card", getBoundingClientRect(){return {top:-60};}, closest(selector){return selector === "[data-team-org-stage]" ? {} : null;}};
currentAnchor = chartAnchor;
const chartScroll = context.captureSnapshotScrollAnchor();
assert.strictEqual(chartScroll.id, "", "a clipped canvas card became the page scroll anchor");
context.restoreSnapshotScrollAnchor(chartScroll);
assert.strictEqual(scrolls[scrolls.length - 1][1], 290, "a canvas card moved the page scroll position");
const detailAnchor = {id:"team-alpha", getBoundingClientRect(){return {top:-60};}, closest(selector){return selector === "[data-team-detail]" ? {} : null;}};
currentAnchor = detailAnchor;
assert.strictEqual(context.captureSnapshotScrollAnchor().id, "", "a node inside [data-team-detail] became the page scroll anchor");
const sameVisible = {dataset:{view:"inbox"}, value:"current"};
const changedVisible = {dataset:{view:"inbox"}, value:"new"};
const hiddenChanged = {dataset:{view:"cost"}, value:"new hidden content"};
assert.strictEqual(context.snapshotVisibleContentChanged({document:{title:"demo"}, views:[sameVisible, hiddenChanged]}), false, "a hidden-only change would announce");
assert.strictEqual(context.snapshotVisibleContentChanged({document:{title:"demo"}, views:[changedVisible]}), true, "a visible change would not announce");
`
	runPageScript(t, harness, block)
}

// A live update gives the page a new write token. The Inbox reads the
// current token at each send, so the server accepts its answers.
func TestInboxReadsTheCurrentWriteToken(t *testing.T) {
	block := pageScriptBlock(t, "  // The Inbox answer controls start once inbox.js has loaded.", "\n  var liveNode =")
	runPageScript(t, `
const vm = require("vm"), assert = require("assert");
let page = null;
const context = {
  writeToken: "old-token",
  afterPageScripts(run) { run(); },
  document: {getElementById(id) { return id === "inbox" ? {dataset: {writeToken: "old-token"}} : null; }},
  window: {amqInbox: {start(given) { page = given; return {restore(){}, capture(){ return null; }}; }}},
  say(){}, signoff(){}, newActionId(){}, validActionId(){}, fresh(){ return true; }, storageKey: "amq-board-ui:/work"
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
assert.strictEqual(page.token(), "old-token");
assert.strictEqual(page.storageKey, "amq-board-ui:/work", "the Inbox does not get the page storage key for its request ids");
// applyFreshPage sets writeToken from the new snapshot.
vm.runInContext('writeToken = "new-token";', context);
assert.strictEqual(page.token(), "new-token", "the Inbox kept the old write token after a live update");
`, block)
}
