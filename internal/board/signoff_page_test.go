package board

import (
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestOneWayAnswerClickUsesSignoffWithoutClientHold(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	page, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(page)
	start := strings.Index(source, `content.addEventListener("click", async function (event) {
      var button = event.target.closest("[data-option],`)
	end := strings.Index(source[start:], "\n    content.addEventListener(\"click\", async function (event) {\n      var button = event.target.closest(\"[data-overrule-option]\")")
	if start < 0 || end < 0 {
		t.Fatal("answer click block not found")
	}
	harness := `const assert = require("assert");
var click, signoffCalls = 0, holds = 0, fetches = 0;
var row = {dataset:{question:"q-1", oneWay:"true"}};
var button = {dataset:{option:"Go"}, disabled:false, textContent:"Choose Go",
  hasAttribute(name){return name === "data-option";},
  closest(selector){if (selector === "[data-question]") return row; return button;}, setAttribute(){}, removeAttribute(){}};
var content = {addEventListener(name, fn){if (name === "click") click = fn;}};
var answerRows = new Map(), answerDeliveries = new Map();
var confirmedAt = Date.now(), freshnessWindow = 60, writeToken = "token";
Object.defineProperty(globalThis, "navigator", {value:{onLine:true}, configurable:true});
var window = {amqInboxKeys:{holdThenSend(){holds++;}}};
var document = {body:{dataset:{answerHoldMs:"15000"}}};
function disable() {}
function stale() { return false; }
function result() {}
function rememberDelivery() {}
function fetch() { fetches++; throw new Error("ordinary answer POST reached"); }
async function signoff(target, payload) { signoffCalls++; assert.strictEqual(target, row); assert.strictEqual(payload.option, "Go"); return null; }
` + source[start:start+end] + `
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
	keys, err := os.ReadFile("web/inbox_keys.js")
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	startPayload, err := json.Marshal(TeamCreateBrowserStart{Version: 1, ActionID: "A-01234567-fedcba098765",
		PreviewedAt: "2026-12-20T00:00:00Z", ConfirmationDigest: strings.Repeat("d", 64),
		Request: `{"schema_version":2,"name":"mixed","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5"}],"launcher":"tmux"}`})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeTeamCreateBrowserStartPayload(string(startPayload)); err != nil {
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
var keyboardInbox = {dataset: {writeToken: "token"}, contains(candidate) { return candidate === row; }};
var keyboardContent = {addEventListener(name, fn) { if (name === "keydown") { keydown = fn; } }, querySelector() { return null; }};
document.getElementById = function (id) { if (id === "inbox") { return keyboardInbox; } if (id === "content") { return keyboardContent; } return null; };
global.window = {addEventListener() {}, setTimeout() {}};
var currentDocumentView = null;
document.querySelectorAll = function (selector) {
  if (selector === "main#content > section.view") { return currentDocumentView ? [currentDocumentView] : []; }
  return [];
};
document.querySelector = function (selector) { if (selector === "[data-write-token]") { return currentDocumentView; } return null; };
var serverViews = {}, views = [], sendForms = new Map(), writeAuthority = null, writeToken = "";
var snapshot = {}, ownerOverlayCleared = false, menuButton = null, timeNode = null;
var publishedAt = NaN, confirmedAt = NaN, staleNode = null, freshnessNode = null;
var freshnessWindow = Infinity, attachableTasks = new Map(), taskLabels = new Map();
function captureSnapshotScrollAnchor() { return {}; }
function captureAnswerDeliveries() { return new Map(); }
function save() {}
function dispatchKey() { return ""; }
function addTask() {}
function restoreOrderControls() {}
var teamStarts = 0;
function startNewTeam() { teamStarts++; }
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
` + string(keys) + `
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

  var team = fixture();
  flow = amqSignoffFlow(team.deps);
  var teamPayload = ` + strconv.Quote(string(startPayload)) + `;
  pending = flow(row, {action: "team.create", action_id: "A-01234567-fedcba098765", payload: teamPayload}, function (message) { team.reports.push(message); });
  await flush();
  team.timers[0].fn();
  if (!await pending || team.answers.length !== 1 || team.verifications.length !== 1) { throw new Error("team signoff did not complete"); }
  for (const body of [team.verifications[0], team.answers[0]]) {
    if (body.action_id !== "A-01234567-fedcba098765" || body.payload !== teamPayload) { throw new Error("team envelope changed in signoff"); }
  }
  if (!team.reports.some(function (message) { return message.includes("the team has not started"); })) { throw new Error("team hold used answer-oriented text"); }

  // PR #2816 review: manual refresh must keep the New team Undo hold attached.
  var refreshedTeam = fixture();
  var teamControls = button();
  var teamView = {id: "new-team", dataset: {view: "new-team", writeToken: "token"},
    closest(selector) { if (selector === "[data-write-token]") { return teamView; } return null; },
    querySelector(selector) { if (selector === ".answer-controls") { return teamControls; } return null; },
    querySelectorAll() { return []; },
    replaceWith(node) { currentDocumentView = node; this.replacedBy = node; }};
  var nextTeamView = {id: "new-team", dataset: {view: "new-team"},
    cloneNode() { return this; }, querySelectorAll() { return []; }};
  var nextTeamContent = {querySelector() { return null; }};
  var nextTeamDocument = {title: "Board", body: {dataset: {defaultView: "new-team", answerHoldMs: "15000"}},
    getElementById(id) { if (id === "content") { return nextTeamContent; } return null; }, querySelector() { return null; }};
  currentDocumentView = teamView;
  flow = amqSignoffFlow(refreshedTeam.deps);
  pending = flow(teamView, {action: "team.create", action_id: "A-01234567-fedcba098765", payload: teamPayload}, function () {});
  await flush();
  undo = teamControls.children[teamControls.children.length - 1];
  applyFreshPage({views: [nextTeamView], document: nextTeamDocument, model: {catalogue: []}});
  if (currentDocumentView !== teamView || teamView.replacedBy || teamStarts !== 0 || !undo || undo.parentNode !== teamControls) { throw new Error("manual refresh detached the New team Undo hold"); }
  undo.listeners.click();
  if (await pending !== null || refreshedTeam.answers.length !== 0 || refreshedTeam.cancels.length !== 1) { throw new Error("Undo after New team refresh posted an answer or missed cancel"); }
  applyFreshPage({views: [nextTeamView], document: nextTeamDocument, model: {catalogue: []}});
  if (currentDocumentView !== nextTeamView || teamView.replacedBy !== nextTeamView || teamStarts !== 1) { throw new Error("New team view stayed stale after the Undo hold ended"); }

  var undone = fixture();
  flow = amqSignoffFlow(undone.deps);
  pending = flow(row, {action: "answer", item: "item", option: "go"}, function (message) { undone.reports.push(message); });
  await flush();
  var undo = controls.children[controls.children.length - 1];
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
    if (!row.amqSignoffCancel || window.amqInboxKeys.pending()) { throw new Error("signed hold was not active outside the ordinary hold map"); }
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
