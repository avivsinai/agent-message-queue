package board

import (
	"encoding/json"
	"maps"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

func TestAnswerHoldReachesPage(t *testing.T) {
	var out strings.Builder
	if err := WriteHTML(&out, Model{Config: DefaultConfig()}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `data-answer-hold-ms="15000"`) {
		t.Fatal("page does not carry the 15 s answer hold")
	}
	if !strings.Contains(pageJS, "holdThenSend") || !strings.Contains(pageCSS, ".answer-hold") {
		t.Fatal("keyboard assets are not wired into the page")
	}
	pane, err := PaneJSON(Model{Config: DefaultConfig()})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pane), `"answer_hold_ms":15000`) {
		t.Fatalf("effective answer hold missing from pane: %s", pane)
	}
}

func TestInboxKeyboardGuardsReachLiveMarkup(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow)
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Go","effect":"allow"},{"label":"Deny deploy","effect":"deny"},{"label":"Deny.","effect":"deny"},{"label":"Denylist","effect":"allow"},{"label":"Keep blocked","effect":"deny"},{"label":"Uppercase","effect":"ALLOW"}],"recommended":"Deny deploy","door":"one-way","blocking":true}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	var page strings.Builder
	if err := writeLiveHTML(&page, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`data-door="one-way"`,
		`tabindex="0"`,
		// Enter and Accept recommendation take no default box on a one-way
		// door; the server marks none there.
		`class="option" data-option="Deny deploy" data-effect="deny" data-deny`,
		`data-option="Keep blocked" data-effect="deny" data-deny`,
		`data-option="Go" data-effect="allow"`,
		`data-option="Uppercase" data-effect="" data-deny disabled`,
		`data-option="Deny." data-effect="deny" data-deny disabled`,
		`data-option="Denylist" data-effect="allow" disabled`,
	} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("live Inbox markup lacks %s", want)
		}
	}
	var staticPage strings.Builder
	if err := WriteHTML(&staticPage, m, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(staticPage.String(), `tabindex="0"`) {
		t.Error("read-only Inbox cards add dead Tab stops")
	}
}

func publishedPermissionQuestion(t *testing.T) format.Message {
	t.Helper()
	home := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(home, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	payload, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": "/work/keyboard",
		"tool_input": map[string]any{"command": "go test ./..."},
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := permlearn.ParseAtRoot(payload, requestNow, "/work/keyboard")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := permlearn.RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	if err := permlearn.Publish(root, "native", event, requestNow, filepath.Join(home, "settings.json")); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root.Base(), "agents", "user", "inbox", "new", "*.md"))
	if err != nil || len(files) != 1 {
		t.Fatalf("published questions = %v, %v", files, err)
	}
	published, err := format.ReadMessageFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return published
}

func TestInboxKeyboardAnswerFlow(t *testing.T) {
	published := publishedPermissionQuestion(t)
	ask := requestMessage(published.Header.ID, "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow)
	ask.Context = maps.Clone(published.Header.Context)
	ask.Context[format.TaskRefKey] = "p2p/lead__user"
	model := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	var rendered strings.Builder
	if err := writeLiveHTML(&rendered, model, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered.String(), `class="option recommended-choice" data-option="Keep blocked" data-effect="" data-deny`) {
		t.Fatal("published untyped Keep blocked does not require a digit")
	}
	decision, ok, err := format.ParseDecision(published.Header.Context)
	if err != nil || !ok {
		t.Fatalf("published decision = %t, %v", ok, err)
	}
	publishedOption := decision.Options[0]
	for _, option := range decision.Options {
		if option.Label == decision.Recommended {
			publishedOption = option
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise Inbox keyboard answers")
	}
	block := inboxScriptWith(t, "restoreOption", "requireReselect")
	harness := `const vm = require("vm");
const assert = require("assert");
let now = 0, nextTimer = 1, timers = [], keydown, focusin, pagehide, activeElement, answerClick;
let deferAnswers = false, deferredResponse, deferredOutcome;
let row, optionButtons, controls, result, note, own;
const sends = [], clicks = [], dispatched = [];
function tick(ms) {
  const target = now + ms;
  for (;;) {
    timers.sort((a, b) => a.at - b.at);
    const next = timers.find(t => !t.done && t.at <= target);
    if (!next) break;
    next.done = true; now = next.at; next.fn();
  }
  now = target;
}
function text(node) {
  if (!node) return "";
  return (node.textContent || "") + (node.children || []).map(text).join("");
}
function node(label) {
  return {textContent:label || "", children:[], dataset:{}, classList:{toggle(){}},
    appendChild(child){this.children.push(child); child.parentNode = this;},
    setAttribute(name, value){this[name] = value;}, removeAttribute(){},
    remove(){if (this.parentNode) this.parentNode.children = this.parentNode.children.filter(n => n !== this);}};
}
function makeRow(door) {
  controls = node(); result = node(); note = node(); own = node();
  const checkButton = {dataset:{}, textContent:""}, check = node();
  check.hidden = true;
  check.querySelector = selector => selector === "button" ? checkButton : null;
  const ownText = {value:"wait for CI", focus(){activeElement = this;}};
  own.querySelector = () => ownText;
  row = {dataset:{question:"q-1", door:door}, isConnected:true, tabIndex:-1,
    focus(){activeElement = this; if (focusin) focusin({target:this});},
    querySelector(selector){
      if (selector === ".answer-controls") return controls;
      if (selector === ".answer-result") return result;
      if (selector === ".answer-note") return note;
      if (selector === ".check-thread") return check;
      if (selector === "[data-acknowledge]") return row.ackButton;
      // The server marks no default box on a one-way door.
      if (selector === ".recommended-choice[data-option]") return door === "one-way" ? null : optionButtons[0];
      if (selector === ".own-words") return own;
      if (selector === ".own-words textarea") return ownText;
      return null;
    },
    querySelectorAll(selector){return selector.includes("[data-option]") ? optionButtons : [];},
    closest(selector){return selector === "[data-question]" ? this : null;}};
  inbox.row = row; inbox.rows = [row];
  optionButtons = ["Allow deploy", "Deny deploy"].map(function(label){
    return {dataset:{option:label, effect:label === "Deny deploy" ? "deny" : "allow"}, textContent:label, disabled:false,
      classList:{toggle(name, on){this[name] = on;}}, setAttribute(){}, removeAttribute(){},
      hasAttribute(name){return name === "data-option" || (name === "data-deny" && this.dataset.effect !== "allow");},
      closest(selector){if (selector === "[data-question]") return row; if (selector.includes("[data-option]")) return this; return null;},
      click(){answerClick({target:this});}};
  });
  row.answerButton = {dataset:{}, textContent:"Send answer", disabled:false,
    classList:{toggle(){}}, setAttribute(){}, removeAttribute(){},
    hasAttribute(name){return name === "data-answer";},
    closest(selector){if (selector === "[data-question]") return row; if (selector.includes("[data-answer]")) return this; return null;},
    click(){answerClick({target:this});}};
  row.ackButton = {dataset:{}, textContent:"Acknowledge", disabled:false,
    classList:{toggle(){}}, setAttribute(){}, removeAttribute(){},
    hasAttribute(name){return name === "data-acknowledge";},
    closest(selector){if (selector === "[data-question]") return row; if (selector.includes("[data-acknowledge]")) return this; return null;},
    click(){click(this);}};
}
let inbox = {dataset:{writeToken:"token"},
  querySelectorAll(){return this.rows;}, contains(candidate){return this.rows.includes(candidate);},
  addEventListener(name, fn){if (name === "keydown") keydown = fn;}};
const content = {querySelectorAll(){return inbox.rows;},
  addEventListener(name, fn){if (name === "click") clicks.push(fn); if (name === "keydown") keydown = fn; if (name === "focusin") focusin = fn;}};
const document = {body:{dataset:{answerHoldMs:"15000"}}, addEventListener(){},
  getElementById(id){if (id === "inbox") return inbox; if (id === "content") return content; return null;},
  createElement(){return node();}, createTextNode(value){return node(value);}};
const window = {
  setTimeout(fn, ms){const timer = {fn:fn, at:now + ms, done:false}; timers.push(timer); return timer;},
  clearTimeout(timer){if (timer) timer.done = true;}, setInterval(){},
  dispatchEvent(event){dispatched.push(event.type);},
  addEventListener(name, fn){if (name === "pagehide") pagehide = fn;}};
makeRow("");
// Review finding: j/k navigation must skip rows hidden by the type filter.
const filteredRow = {hidden:true, dataset:{question:"filtered"}, focus(){throw new Error("filtered row received focus");}, closest(){return this;}, querySelector(selector){if (selector === ".answer-controls") return controls; if (selector === ".answer-result") return result; if (selector === ".answer-note") return note; return null;}, querySelectorAll(){return [];}};
inbox.rows.push(filteredRow);
const page = {token(){return "token";}, confirmedAt:Date.now(), say(){}, fresh(){return Date.now() - this.confirmedAt <= 60000;},
  validActionId(){return true;}, newActionId(){return "A-01234567-abcdef012345";}};
const context = {document, window, Map, WeakMap, Number, console, URLSearchParams, Event:function(type){this.type = type;}, navigator:{onLine:true},
  fetch(url, request){
    const payload = JSON.parse(request.body);
    const sent = {label:payload.option, keepalive:request.keepalive === true};
    if (payload.text !== undefined) sent.text = payload.text;
    if (payload.disposition !== undefined) sent.disposition = payload.disposition;
    if (payload.action !== "answer") sent.action = payload.action;
    sends.push(sent);
    const response = () => {
      const uncertain = deferredOutcome === "unconfirmed";
      return {ok:!uncertain, status:uncertain ? 500 : 200, json(){return Promise.resolve(uncertain ? {check_thread:"amq trace --id absent", reason:"the rule may already be in settings"} : {id:"reply-1", recipient:"agent"});}};
    };
    if (deferAnswers) return new Promise(resolve => {deferredResponse = () => resolve(response());});
    return Promise.resolve(response());
  }};
vm.createContext(context);
vm.runInContext(SOURCE, context);
const answers = window.amqInbox.start(page);
answerClick = clicks.find(fn => fn.toString().includes('action: "answer"') && fn.toString().includes("payload.option"));
function key(value, target, extra) {
  const event = Object.assign({key:value, target:target || row, preventDefault(){this.defaultPrevented = true;}}, extra || {});
  keydown(event);
  return event;
}
function newRow(door) { makeRow(door); }
function focus(target) { activeElement = target; if (focusin) focusin({target:target}); }
function click(target) { clicks.forEach(fn => fn({target:target, preventDefault(){}})); }

key("j", row);
assert.strictEqual(activeElement, row, "j focused a row hidden by the type filter");

newRow("");
key("2");
assert.strictEqual(sends.length, 0, "a digit sent without Enter");
key("Enter");
assert.strictEqual(sends.length, 0, "Enter sent before the hold");
assert.ok(text(controls).includes('Sending "Deny deploy" in 15 s.'), "hold does not name the deny");
tick(14999);
assert.strictEqual(sends.length, 0, "answer sent before 15 s");
tick(1);
assert.deepStrictEqual(sends, [{label:"Deny deploy", keepalive:false}], "hold did not send exactly once");
assert.deepStrictEqual(dispatched, [], "hold expiry resumed polling before the send");

newRow("one-way");
key("Enter");
assert.strictEqual(sends.length, 1, "one-way Enter alone sent the recommendation");
assert.ok(result.textContent.includes("pick 1-9 first"), "one-way hint is missing");
tick(15000);
assert.strictEqual(sends.length, 1, "one-way hint armed a timer");
key("1"); key("Enter"); tick(15000);
assert.strictEqual(sends.length, 2, "one-way explicit digit plus Enter did not send");

newRow("");
key("2"); key("Enter");
assert.strictEqual(window.amqInbox.pending(), true, "hold was not visible to polling");
key("z");
assert.strictEqual(window.amqInbox.pending(), false, "cancel did not release polling");
assert.deepStrictEqual(dispatched, ["amq-hold-end"], "cancel did not resume polling");
tick(15000);
assert.strictEqual(sends.length, 2, "z did not cancel the hold");
newRow("");
key("1"); key("Enter"); key("Escape"); tick(15000);
assert.strictEqual(sends.length, 2, "Escape did not cancel the hold");

newRow("");
key("Enter");
assert.strictEqual(sends.length, 2, "ordinary Enter sent before the hold");
tick(15000);
assert.strictEqual(sends.length, 3, "ordinary Enter did not use the recommendation");

newRow("");
optionButtons[0].dataset.option = PUBLISHED_LABEL;
optionButtons[0].dataset.effect = PUBLISHED_EFFECT;
const beforePublished = sends.length;
key("Enter"); tick(15000);
assert.strictEqual(sends.length, beforePublished, "bare Enter queued the real untyped Keep blocked option");
assert.ok(result.textContent.toLowerCase().includes("pick 1-9 first"), "untyped published option did not ask for a digit");

newRow("");
key("1"); key("Enter"); pagehide();
assert.deepStrictEqual(sends[3], {label:"Allow deploy", keepalive:true}, "pagehide did not flush with keepalive");
tick(15000);
assert.strictEqual(sends.length, 4, "pagehide and the timer both sent");
newRow("one-way");
key("1"); key("Enter"); pagehide(); tick(15000);
assert.strictEqual(sends.length, 4, "pagehide sent a one-way answer early");
newRow("");
key("2"); key("Enter"); pagehide(); tick(15000);
assert.strictEqual(sends.length, 4, "pagehide sent a denial early");
newRow("");
optionButtons[1].dataset.option = "Keep blocked";
key("2"); key("Enter");
assert.ok(text(controls).includes("Keep blocked"), "typed effect changed the visible answer");
pagehide(); tick(15000);
assert.strictEqual(sends.length, 4, "pagehide sent a typed denial with a non-Deny label");
newRow("");
optionButtons[0].dataset.effect = "";
key("1"); key("Enter"); pagehide(); tick(15000);
assert.strictEqual(sends.length, 4, "pagehide flushed a missing effect");

// Replacing the view keeps the persistent content listener alive.
inbox = {dataset:{writeToken:"token"}, querySelectorAll(){return this.rows;},
  contains(candidate){return this.rows.includes(candidate);},
  addEventListener(){throw new Error("replacement view was rebound");}};
newRow("");
key("1"); key("Enter"); tick(15000);
assert.strictEqual(sends.length, 5, "replacement view lost the keyboard listener");

// Moving from an armed row to a button clears the stale row answer.
{
  newRow("");
  key("1");
  focus(optionButtons[1]);
  assert.strictEqual(row.dataset.armedOption, undefined, "button focus kept the row answer armed");
  assert.strictEqual(result.textContent, "", "button focus kept the stale armed status");
  const before = sends.length;
  key("Enter", optionButtons[1]);
  optionButtons[1].click(); tick(15000);
  assert.strictEqual(sends.length, before + 1, "focused button did not send exactly once");
  assert.strictEqual(sends[sends.length - 1].label, "Deny deploy", "focused button sent the stale row answer");
}

// A digit on a focused button moves Enter to the armed row option.
{
  newRow("");
  key("2", optionButtons[0]);
  assert.strictEqual(activeElement, row, "arming did not move focus to the row");
  key("Enter", activeElement);
  optionButtons[0].click();
  tick(15000);
  assert.strictEqual(sends[sends.length - 1].label, "Deny deploy", "the focused button replaced the armed answer");
}

// Focused controls keep their native Enter behavior.
{
  newRow("");
  const focused = key("Enter", optionButtons[1]);
  assert.strictEqual(focused.defaultPrevented, undefined, "focused button Enter was swallowed");
  optionButtons[1].click(); tick(15000);
  assert.strictEqual(sends[sends.length - 1].label, "Deny deploy", "focused control did not act");
  newRow("");
  const typed = key("Enter", row.answerButton);
  assert.strictEqual(typed.defaultPrevented, undefined, "free-text Send was swallowed");
  row.answerButton.click(); tick(15000);
  assert.strictEqual(sends[sends.length - 1].text, "wait for CI", "typed answer was dropped");
}

// Modified keys and editable fields never answer.
{
  newRow("");
  const modified = key("1", row, {metaKey:true});
  assert.strictEqual(row.dataset.armedOption, undefined, "Meta+digit armed an option");
  assert.strictEqual(modified.defaultPrevented, undefined, "Meta+digit swallowed a browser shortcut");
  const count = sends.length;
  key("Enter", row, {altKey:true}); tick(15000);
  assert.strictEqual(sends.length, count, "Alt+Enter sent an answer");
  const ce = {isContentEditable:true, closest(selector){return selector === "[data-question]" ? row : null;}};
  key("2", ce); key("Enter", ce); tick(15000);
  assert.strictEqual(sends.length, count, "contenteditable triggered an answer");
}

// Navigation still works while another row holds an answer.
{
  newRow(""); const a = row;
  key("Enter");
  makeRow(""); const b = row; inbox.rows = [a, b];
  key("j", a);
  assert.strictEqual(activeElement, b, "j did not move focus during a hold");
  key("z", b); tick(15000);
}

// A recommended denial needs an explicit digit.
{
  newRow(""); optionButtons.reverse();
  key("Enter");
  assert.strictEqual(row.dataset.delivery, undefined, "recommended denial started a hold");
  assert.ok(result.textContent.toLowerCase().includes("pick 1-9 first"), "recommended denial hint is missing");
}

// One helper picks the recommended box for Accept recommendation and Enter and gives
// none on a one-way door. Accept is an explicit click, so it answers even a
// recommended denial that Enter alone refuses.
{
  function acceptButton() {
    return {dataset:{}, disabled:false, closest(selector){if (selector === "[data-accept-recommended]") return this; if (selector === "[data-question]") return row; return null;}};
  }
  newRow("");
  let before = sends.length;
  click(acceptButton()); tick(15000);
  assert.strictEqual(sends.length, before + 1, "Accept did not send once");
  assert.strictEqual(sends[sends.length - 1].label, "Allow deploy", "Accept did not answer with the recommended box");
  newRow(""); optionButtons.reverse();
  before = sends.length;
  click(acceptButton()); tick(15000);
  assert.strictEqual(sends[sends.length - 1].label, "Deny deploy", "Accept refused a recommended denial");
  newRow("one-way");
  before = sends.length;
  click(acceptButton()); tick(15000);
  assert.strictEqual(sends.length, before, "Accept answered a one-way door");
}

// The Undo button cancels before any request.
{
  newRow(""); key("Enter");
  const undo = controls.children[0].children[1];
  undo.closest = function(selector){if (selector === "[data-undo-answer]") return this; if (selector === "[data-question]") return row; return null;};
  click(undo); tick(15000);
  assert.ok(result.textContent.includes("cancelled"), "Undo button did not cancel");
}

newRow("");
const elsewhere = {};
activeElement = elsewhere;
window.amqInbox.restoreOption(row, "Deny deploy");
assert.strictEqual(activeElement, elsewhere, "restoring an armed card stole focus");
assert.strictEqual(row.dataset.armedOption, "2", "the unchanged option was not restored");
const beforeRestore = sends.length;
key("Enter"); tick(15000);
assert.strictEqual(sends.length, beforeRestore + 1, "the restored answer did not send");
assert.strictEqual(sends[sends.length - 1].label, "Deny deploy", "restoration changed the armed answer");

newRow("");
window.amqInbox.restoreOption(row, "No longer offered");
const beforeReselect = sends.length;
key("Enter"); tick(15000);
assert.strictEqual(sends.length, beforeReselect, "a replaced option fell back to the recommendation");
assert.strictEqual(row.dataset.reselectRequired, "true", "a missing option did not require reselection");

newRow("");
key("2");
window.amqInbox.requireReselect(row, "Focus moved. Pick 1-9 first.");
assert.strictEqual(row.dataset.armedOption, undefined, "reselection kept an armed answer");
assert.strictEqual(result.textContent, "Focus moved. Pick 1-9 first.", "reselection kept the stale armed status");
const beforePriority = sends.length;
key("Enter"); tick(15000);
assert.strictEqual(sends.length, beforePriority, "a restored option bypassed reselection");
key("1"); key("Enter"); tick(15000);
assert.strictEqual(sends[sends.length - 1].label, "Allow deploy", "a new selection did not send");

newRow("");
window.amqInbox.requireReselect(row, "Focus moved. Pick 1-9 first.");
const beforeUnarmed = sends.length;
key("Enter"); tick(15000);
assert.strictEqual(sends.length, beforeUnarmed, "focus reselection sent the recommendation");
key("2"); key("Enter"); tick(15000);
assert.strictEqual(sends.length, beforeUnarmed + 1, "unarmed reselection did not send exactly once");
assert.strictEqual(sends[sends.length - 1].label, "Deny deploy", "unarmed reselection sent the wrong option");

newRow("");
row.dataset.delivery = "unconfirmed";
result.textContent = "Delivery unconfirmed. Check the thread:";
window.amqInbox.requireReselect(row, "Focus moved. Pick 1-9 first.");
assert.strictEqual(result.textContent, "Delivery unconfirmed. Check the thread:", "reselection overwrote the delivery receipt");
assert.strictEqual(row.dataset.reselectRequired, "true", "delivery row lost reselection");

newRow("");
key("Enter");
const beforeStale = sends.length;
page.confirmedAt = Date.now() - 61000;
tick(15000);
assert.strictEqual(sends.length, beforeStale, "stale snapshot sent an answer");
assert.ok(result.textContent.startsWith("Not sent"), "stale send refusal is not visible");

newRow("");
const editable = {closest(selector){if (selector === "[data-question]") return row; return selector.includes("input") ? this : null;}};
const beforeEditable = sends.length;
const editableDigit = key("2", editable);
assert.strictEqual(editableDigit.defaultPrevented, undefined, "editable digit was swallowed");
assert.strictEqual(row.dataset.armedOption, undefined, "editable digit armed an option");
key("Enter", editable); tick(15000);
assert.strictEqual(sends.length, beforeEditable, "editable text triggered a keyboard answer");

// Permission Deny needs two clicks on the same live card.
{
  page.confirmedAt = Date.now();
  newRow("");
  row.dataset.permlearn = "true";
  optionButtons[1].dataset.option = "Keep blocked";
  optionButtons[1].dataset.effect = "";
  const beforeDeny = sends.length;
  optionButtons[1].click();
  assert.strictEqual(sends.length, beforeDeny, "first Deny click posted a decision");
  assert.strictEqual(row.dataset.permlearnConfirm, "Keep blocked", "first Deny click did not arm confirmation");

  newRow("");
  row.dataset.permlearn = "true";
  optionButtons[1].dataset.option = "Keep blocked";
  optionButtons[1].dataset.effect = "";
  optionButtons[1].click(); tick(15000);
  assert.strictEqual(sends.length, beforeDeny, "a refreshed card accepted the previous first click");
  optionButtons[1].click(); tick(15000);
  assert.strictEqual(sends.length, beforeDeny + 1, "two clicks on one live card did not record Deny");
  assert.strictEqual(sends[sends.length - 1].action, "permlearn.block", "Deny used the generic answer action");
}

(async function(){
  page.confirmedAt = Date.now();
  // Acknowledge uses the existing answer endpoint but leaves the question
  // and its choices available after the passive status reply.
  newRow("");
  const beforeAcknowledge = sends.length;
  row.ackButton.click(); tick(15000);
  await new Promise(resolve => setImmediate(resolve));
  assert.strictEqual(sends.length, beforeAcknowledge + 1, "Acknowledge did not post");
  assert.strictEqual(sends[sends.length - 1].disposition, "acknowledge", "Acknowledge used new answer semantics");
  assert.strictEqual(sends[sends.length - 1].text, "Acknowledged.", "Acknowledge changed the status body");
  assert.strictEqual(row.dataset.delivery, undefined, "Acknowledge locked the open question");
  assert.ok(optionButtons.every(button => !button.disabled), "Acknowledge disabled the choices");
  assert.notStrictEqual(own.hidden, true, "Acknowledge hid the answer form");
  assert.strictEqual(row.ackButton.disabled, true, "Acknowledge stayed enabled after success");
  assert.strictEqual(row.ackButton.textContent, "Acknowledged", "Acknowledge did not show its receipt");
  // A spent Acknowledge stays disabled across a live update, so a second
  // press cannot send a second status reply.
  const acknowledged = answers.capture();
  makeRow("");
  answers.restore(acknowledged);
  assert.strictEqual(row.ackButton.disabled, true, "a live update re-enabled Acknowledge");
  assert.strictEqual(row.ackButton.textContent, "Acknowledged", "a live update lost the Acknowledged receipt");
  assert.strictEqual(row.dataset.delivery, undefined, "a live update locked the acknowledged question");
  assert.ok(optionButtons.every(button => !button.disabled), "a live update disabled the choices of an acknowledged question");
  const afterAcknowledge = sends.length;
  row.ackButton.click(); tick(15000);
  await new Promise(resolve => setImmediate(resolve));
  assert.strictEqual(sends.length, afterAcknowledge, "a second Acknowledge sent a second status reply");

  deferAnswers = true;
  newRow("");
  key("1"); key("Enter"); tick(15000);
  const oldRow = row;
  const inFlight = answers.capture();
  makeRow("");
  const liveRow = row;
  answers.restore(inFlight);
  assert.strictEqual(liveRow.dataset.delivery, "sending", "replacement did not restore sending");
  deferredResponse();
  await new Promise(resolve => setImmediate(resolve));
  assert.strictEqual(liveRow.dataset.delivery, "sent", "completion did not reach the replacement row");
  assert.ok(result.textContent.startsWith("Sent to agent: Allow deploy."), "replacement lost the Sent receipt");
  assert.strictEqual(oldRow.dataset.delivery, "sending", "detached row received the live completion");

  newRow("");
  row.dataset.question = "q-2";
  key("1"); key("Enter"); tick(15000);
  const removedRow = row;
  const removedState = answers.capture();
  inbox.rows = [];
  answers.restore(removedState);
  deferredResponse();
  await new Promise(resolve => setImmediate(resolve));
  makeRow("");
  row.dataset.question = "q-2";
  const returnedRow = row;
  answers.restore(answers.capture());
  assert.strictEqual(returnedRow.dataset.delivery, "sent", "returned row lost the persistent Sent state");
  assert.ok(result.textContent.startsWith("Sent to agent: Allow deploy."), "returned row lost the Sent receipt");
  assert.ok(optionButtons.every(button => button.disabled), "returned row was re-enabled");
  const posts = sends.length;
  optionButtons[0].click(); tick(15000);
  assert.strictEqual(sends.length, posts, "returned row sent a second POST");

  newRow("");
  row.dataset.question = "q-3";
  key("1"); key("Enter"); tick(15000);
  const uncertainState = answers.capture();
  inbox.rows = [];
  answers.restore(uncertainState);
  deferredOutcome = "unconfirmed";
  deferredResponse();
  await new Promise(resolve => setImmediate(resolve));
  makeRow("");
  row.dataset.question = "q-3";
  answers.restore(answers.capture());
  assert.strictEqual(row.dataset.delivery, "unconfirmed", "returned row lost its unconfirmed state");
  assert.strictEqual(result.textContent, "Delivery unconfirmed. Check the thread:", "returned row lost its unconfirmed message");
  // PR 3063 review finding: the page dropped the reason of an unknown result.
  assert.strictEqual(note.textContent, "the rule may already be in settings", "unconfirmed row does not show the reason");
  const returnedCheck = row.querySelector(".check-thread");
  assert.strictEqual(returnedCheck.hidden, false, "returned unconfirmed row hid Check Thread");
  assert.strictEqual(returnedCheck.querySelector("button").dataset.command, "amq trace --id absent", "returned unconfirmed row lost its copy command");
  assert.strictEqual(returnedCheck.querySelector("button").textContent, "Copy thread command (Run from the project folder)", "returned unconfirmed row lost its button text");
  assert.ok(optionButtons.every(button => button.disabled), "returned unconfirmed row was re-enabled");
  console.log("Inbox keyboard answer flow passed");
})().catch(function(error){console.error(error.stack); process.exitCode = 1;});
`
	harness = strings.Replace(harness, "PUBLISHED_LABEL", strconv.Quote(publishedOption.Label), 1)
	harness = strings.Replace(harness, "PUBLISHED_EFFECT", strconv.Quote(publishedOption.Effect), 1)
	harness = strings.Replace(harness, "SOURCE", strconv.Quote(block), 1)
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Inbox keyboard answer flow: %v\n%s", err, out)
	}
}
