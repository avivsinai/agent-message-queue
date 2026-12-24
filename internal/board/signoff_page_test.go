package board

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestOneWayAnswerClickUsesSignoffWithoutClientHold(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	block := pageScriptBlock(t, `content.addEventListener("click", async function (event) {
      var button = event.target.closest("[data-option],`, "\n    content.addEventListener(\"click\", async function (event) {\n      var button = event.target.closest(\"[data-overrule-option]\")")
	harness := `const assert = require("assert");
var click, signoffCalls = 0, holds = 0, fetches = 0;
var row = {dataset:{question:"q-1", oneWay:"true"}, querySelector(){return null;}};
var button = {dataset:{option:"Go"}, disabled:false, textContent:"Choose Go",
  hasAttribute(name){return name === "data-option";},
  closest(selector){if (selector === "[data-question]") return row; return button;}, setAttribute(){}, removeAttribute(){}};
var content = {addEventListener(name, fn){if (name === "click") click = fn;}};
var answerRows = new Map(), answerDeliveries = new Map();
Object.defineProperty(globalThis, "navigator", {value:{onLine:true}, configurable:true});
function holdThenSend() { holds++; }
var document = {body:{dataset:{answerHoldMs:"15000"}}};
function disable() {}
function stale() { return false; }
function result() {}
function rememberDelivery() {}
function markChosen() {}
function labelNode(button) { return button; }
function fetch() { fetches++; throw new Error("ordinary answer POST reached"); }
var page = {token(){return "token";}, async signoff(target, payload) { signoffCalls++; assert.strictEqual(target, row); assert.strictEqual(payload.option, "Go"); return null; }};
` + block + `
(async function () {
  await click({target:button});
  assert.strictEqual(signoffCalls, 1);
  assert.strictEqual(holds, 0);
  assert.strictEqual(fetches, 0);
  console.log("one-way click uses signoff without a client hold");
})().catch(function (err) { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("one-way click: %v\n%s", err, output)
	}
}

// Maintainer #2549 11:26 UTC: live replacement must not strand an active Undo flow.
func TestSignoffPageHoldAndUndo(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	raw, err := os.ReadFile("web/signoff.js")
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	preserveAt := strings.Index(string(page), "amqSignoffPreserveRows(view, nextView)")
	replaceAt := strings.Index(string(page), "view.replaceWith(nextView)")
	if preserveAt < 0 || replaceAt < preserveAt || !strings.Contains(string(page), "pagehide\", function () {\n    if (typeof amqSignoffCancelAll") {
		t.Fatal("live replacement or pagehide is not wired to signoff cancellation")
	}
	applyStart := strings.Index(string(page), "  function applyFreshPage(page) {")
	if applyStart < 0 {
		t.Fatal("applyFreshPage not found")
	}
	applyEnd := strings.Index(string(page)[applyStart:], "\n  function captureSnapshotScrollAnchor()")
	if applyEnd < 0 {
		t.Fatal("applyFreshPage end not found")
	}
	applyFreshPage := string(page)[applyStart : applyStart+applyEnd]
	harness := string(raw) + applyFreshPage + `
global.atob = function (value) { return Buffer.from(value, "base64").toString("binary"); };
global.btoa = function (value) { return Buffer.from(value, "binary").toString("base64"); };
function bytes(value) { return Uint8Array.from(Buffer.from(value)).buffer; }
function button() {
  return {children: [], listeners: {}, parentNode: null,
    appendChild(node) { node.parentNode = this; this.children.push(node); },
    removeChild(node) { this.children = this.children.filter(function (child) { return child !== node; }); node.parentNode = null; },
    addEventListener(name, fn) { this.listeners[name] = fn; }};
}
global.document = {body: {dataset: {}}, activeElement: null, createElement: function () { return button(); }};
var controls = button();
var row = {id: "item", closest() { return {dataset: {writeToken: "token"}}; }, querySelector() { return controls; }};
function fixture() {
  var timers = [], answers = [], verifications = [], cancels = [], reports = [];
  var deps = {
    fetch: async function (path, options) {
      if (path === "signoff/verify") { verifications.push(JSON.parse(options.body)); return {ok: true, json: async function () { return {nonce: "nonce"}; }}; }
      if (path === "signoff/cancel") { cancels.push(JSON.parse(options.body)); return {ok: true, json: async function () { return {cancelled: true}; }}; }
      if (path === "signoff/answer") { answers.push(JSON.parse(options.body)); return {ok: true, json: async function () { return {id: "receipt"}; }}; }
      return {ok: true, json: async function () { return {nonce: "nonce", challenge: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", credential_id: "Y3JlZGVudGlhbC1vbmU", rp_id: "localhost"}; }};
    },
    credentials: {get: async function (request) {
      if (request.publicKey.userVerification !== "required") { throw new Error("UV was not required"); }
      return {rawId: bytes("credential-one"), response: {clientDataJSON: bytes("client"), authenticatorData: bytes("auth"), signature: bytes("signature")}};
    }},
    setTimeout: function (fn, ms) { var timer = {fn: fn, ms: ms, cleared: false}; timers.push(timer); return timer; },
    clearTimeout: function (timer) { timer.cleared = true; }
  };
  return {deps: deps, timers: timers, answers: answers, verifications: verifications, cancels: cancels, reports: reports};
}
async function flush() { for (var index = 0; index < 12; index++) { await Promise.resolve(); } }
var keydown;
var keyboardInbox = {dataset: {writeToken: "token"}, contains(candidate) { return candidate === row; }, querySelector() { return null; }, querySelectorAll() { return []; }};
var keyboardContent = {addEventListener(name, fn) { if (name === "keydown") { keydown = fn; } }, querySelector() { return null; }, querySelectorAll() { return []; }};
document.getElementById = function (id) { if (id === "inbox") { return keyboardInbox; } if (id === "content") { return keyboardContent; } return null; };
global.window = {addEventListener() {}, setTimeout() {}, setInterval() {}};
var currentDocumentView = null;
document.querySelectorAll = function (selector) {
  if (selector === "main#content > .page > section.view") { return currentDocumentView ? [currentDocumentView] : []; }
  return [];
};
document.querySelector = function (selector) { if (selector === "[data-write-token]") { return currentDocumentView; } return null; };
var pageViews = "main#content > .page > section.view";
var serverViews = {}, views = [], sendForms = new Map(), writeAuthority = null, writeToken = "";
var snapshot = {}, ownerOverlayCleared = false, timeNode = null;
var publishedAt = NaN, confirmedAt = NaN, staleNode = null, freshnessNode = null;
var freshnessWindow = Infinity;
function captureSnapshotScrollAnchor() { return {}; }
function captureInbox() { return null; }
var saved = {};
function save() {}
function dispatchKey() { return ""; }
function restoreOrderControls() {}
function restoreReplacedControls() {}
function restoreReplacedInbox() {}
function restoreContentState() {}
function restoreSnapshotScrollAnchor() {}
function syncOwnerNoticeButton() {}
function notifyOwnerItems() {}
function tick() {}
function stateError() {}
function stateText() {}
row.dataset = {question: "item", door: "one-way", delivery: ""};
row.closest = function (selector) { if (selector === "[data-write-token]") { return {dataset: {writeToken: "token"}}; } if (selector === "[data-question]") { return row; } return null; };
document.addEventListener = function () {};
` + assetText(t, "inbox.js") + `
window.amqInbox.start({token() { return "token"; }, say() {}, fresh() { return true; }});
(async function () {
  var success = fixture();
  var flow = amqSignoffFlow(success.deps);
  var pending = flow(row, {action: "answer", item: "item", text: "Ship it", expect: "sha256:dialog"}, function (message) { success.reports.push(message); });
  await flush();
  if (success.answers.length !== 0 || success.verifications.length !== 1 || success.timers.length !== 1 || success.timers[0].ms !== 15000) { throw new Error("answer posted during hold: " + JSON.stringify({answers: success.answers.length, verifications: success.verifications.length, timers: success.timers.length})); }
  success.timers[0].fn();
  var signed = await pending;
  if (!signed || success.answers.length !== 1 || success.answers[0].nonce !== "nonce" || success.answers[0].text !== "Ship it" || success.cancels.length !== 0) { throw new Error("hold did not post exactly once with exact text and no cancel"); }
  if (success.verifications[0].expect !== "sha256:dialog" || success.answers[0].expect !== "sha256:dialog") { throw new Error("dialog digest did not reach verify and final answer"); }
  if ("action_id" in success.answers[0] || "payload" in success.answers[0]) { throw new Error("ordinary answer gained team fields"); }

  // A live refresh replaces the view and moves the active row, with its Undo
  // hold, into the new view.
  var refreshedView = fixture();
  var heldRow = {id: "item", closest() { return {dataset: {writeToken: "token"}}; }, querySelector() { return controls; }};
  var nextRow = {id: "item", replaceWith(node) { this.preserved = node; }};
  var inboxView = {id: "inbox", dataset: {view: "inbox"},
    querySelectorAll(selector) { return selector === ".owner-item" ? [heldRow] : []; },
    replaceWith(node) { currentDocumentView = node; this.replacedBy = node; }};
  var nextInboxView = {id: "inbox", dataset: {view: "inbox"},
    cloneNode() { return this; }, querySelectorAll(selector) { return selector === ".owner-item" ? [nextRow] : []; }};
  var nextContent = {querySelector() { return null; }};
  var nextDocument = {title: "Board", body: {dataset: {defaultView: "inbox", answerHoldMs: "15000"}},
    getElementById(id) { if (id === "content") { return nextContent; } return null; }, querySelector() { return null; }};
  currentDocumentView = inboxView;
  flow = amqSignoffFlow(refreshedView.deps);
  pending = flow(heldRow, {action: "answer", item: "item", option: "go"}, function () {});
  await flush();
  var undo = controls.children[controls.children.length - 1];
  applyFreshPage({views: [nextInboxView], document: nextDocument, model: {catalogue: []}});
  if (currentDocumentView !== nextInboxView || inboxView.replacedBy !== nextInboxView || nextRow.preserved !== heldRow || !undo || undo.parentNode !== controls) { throw new Error("live refresh detached the held row or kept the stale view"); }
  undo.listeners.click();
  if (await pending !== null || refreshedView.answers.length !== 0 || refreshedView.cancels.length !== 1) { throw new Error("Undo after a live refresh posted an answer or missed cancel"); }

  var undone = fixture();
  flow = amqSignoffFlow(undone.deps);
  pending = flow(row, {action: "answer", item: "item", option: "go"}, function (message) { undone.reports.push(message); });
  await flush();
  undo = controls.children[controls.children.length - 1];
  undo.listeners.click();
  if (await pending !== null || undone.answers.length !== 0 || undone.verifications.length !== 1 || undone.cancels.length !== 1 || undone.cancels[0].nonce !== "nonce" || !undone.timers[0].cleared) { throw new Error("Undo did not cancel exactly once without an answer"); }

  var refreshed = fixture();
  flow = amqSignoffFlow(refreshed.deps);
  pending = flow(row, {action: "answer", item: "item", option: "go"}, function () {});
  await flush();
  var replacement = {id: "item", replaceWith(node) { this.preserved = node; }};
  amqSignoffPreserveRows({querySelectorAll() { return [row]; }}, {querySelectorAll() { return [replacement]; }});
  if (replacement.preserved !== row) { throw new Error("refresh detached the active row"); }
  undo = controls.children[controls.children.length - 1];
  undo.listeners.click();
  if (await pending !== null || refreshed.answers.length !== 0 || refreshed.cancels.length !== 1) { throw new Error("Undo after refresh posted an answer or missed cancel"); }

  var detached = fixture();
  flow = amqSignoffFlow(detached.deps);
  pending = flow(row, {action: "answer", item: "item", option: "go"}, function () {});
  await flush();
  amqSignoffPreserveRows({querySelectorAll() { return [row]; }}, {querySelectorAll() { return []; }});
  if (await pending !== null || detached.answers.length !== 0 || detached.cancels.length !== 1) { throw new Error("detached row did not cancel without an answer"); }

  var hidden = fixture();
  flow = amqSignoffFlow(hidden.deps);
  pending = flow(row, {action: "answer", item: "item", option: "go"}, function () {});
  await flush();
  amqSignoffCancelAll();
  if (await pending !== null || hidden.answers.length !== 0 || hidden.cancels.length !== 1) { throw new Error("pagehide posted an answer or missed cancel"); }

  var resolved = fixture();
  flow = amqSignoffFlow(resolved.deps);
  pending = flow(row, {action: "answer", item: "item", option: "go"}, function () {});
  await flush();
  resolved.timers[0].fn();
  amqSignoffCancelAll();
  if (await pending !== null || resolved.answers.length !== 0 || resolved.cancels.length !== 1) { throw new Error("cancel after the timer lost to the final answer"); }

  for (const key of ["z", "Escape"]) {
    var keyed = fixture();
    flow = amqSignoffFlow(keyed.deps);
    pending = flow(row, {action: "answer", item: "item", option: "go"}, function () {});
    await flush();
    if (!row.amqSignoffCancel || window.amqInbox.pending()) { throw new Error("signed hold was not active outside the ordinary hold map"); }
    var prevented = false;
    keydown({key: key, target: row, preventDefault() { prevented = true; }});
    keyed.timers[0].fn();
    if (!prevented || await pending !== null || keyed.answers.length !== 0 || keyed.cancels.length !== 1) { throw new Error(key + " did not cancel the signed answer"); }
  }
  console.log("signoff hold, refresh, keyboard Undo, and pagehide passed");
})().catch(function (err) { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("signoff page: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "signoff hold, refresh, keyboard Undo, and pagehide passed") {
		t.Fatalf("signoff page output: %s", output)
	}
}
