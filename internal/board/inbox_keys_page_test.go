package board

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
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
}

func TestInboxKeyboardAnswerFlow(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise Inbox keyboard answers")
	}
	raw, err := os.ReadFile("web/inbox_keys.js")
	if err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(page)
	start := strings.Index(source, "  var inbox = document.getElementById(\"view-inbox\");")
	end := strings.Index(source[start:], "\n  var states =")
	if start < 0 || end < 0 {
		t.Fatal("Inbox answer script block not found")
	}
	block := "var restoreReplacedInbox = function () {};\n" + source[start:start+end] + string(raw)
	harness := `const vm = require("vm");
const assert = require("assert");
let now = 0, nextTimer = 1, timers = [], keydown, pagehide, activeElement, answerClick;
let row, optionButtons, controls, result, note, own;
const sends = [], clicks = [];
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
  own.querySelector = () => ({focus(){activeElement = this;}});
  row = {dataset:{question:"q-1", door:door}, isConnected:true, tabIndex:-1,
    focus(){activeElement = this;},
    querySelector(selector){
      if (selector === ".answer-controls") return controls;
      if (selector === ".answer-result") return result;
      if (selector === ".answer-note") return note;
      if (selector === ".recommended-choice[data-option]") return optionButtons[0];
      if (selector === ".own-words") return own;
      return null;
    },
    querySelectorAll(selector){return selector === "[data-option]" ? optionButtons : [];},
    closest(selector){return selector === "[data-question]" ? this : null;}};
  inbox.row = row;
  optionButtons = ["Allow deploy", "Deny deploy"].map(function(label){
    return {dataset:{option:label}, textContent:label, disabled:false,
      classList:{toggle(name, on){this[name] = on;}}, setAttribute(){}, removeAttribute(){},
      hasAttribute(name){return name === "data-option";},
      closest(selector){if (selector === "[data-question]") return row; if (selector.includes("[data-option]")) return this; return null;},
      click(){answerClick({target:this});}};
  });
}
let inbox = {dataset:{writeToken:"token"},
  querySelectorAll(){return [this.row];}, contains(candidate){return candidate === this.row;},
  addEventListener(name, fn){if (name === "keydown") keydown = fn;}};
const content = {querySelectorAll(){return [row];},
  addEventListener(name, fn){if (name === "click") clicks.push(fn); if (name === "keydown") keydown = fn;}};
const document = {body:{dataset:{answerHoldMs:"15000"}},
  getElementById(id){if (id === "view-inbox") return inbox; if (id === "content") return content; return null;},
  createElement(){return node();}, createTextNode(value){return node(value);}};
const window = {
  setTimeout(fn, ms){const timer = {fn:fn, at:now + ms, done:false}; timers.push(timer); return timer;},
  clearTimeout(timer){if (timer) timer.done = true;}, setInterval(){},
  addEventListener(name, fn){if (name === "pagehide") pagehide = fn;}};
makeRow("");
const context = {document, window, Map, WeakMap, Number, console, writeToken:"token",
  confirmedAt:Date.now(), freshnessWindow:60, navigator:{onLine:true}, say(){},
  validActionId(){return true;}, newActionId(){return "A-01234567-abcdef012345";},
  fetch(url, request){
    const payload = JSON.parse(request.body);
    sends.push({label:payload.option, keepalive:request.keepalive === true});
    return Promise.resolve({ok:true, status:200, json(){return Promise.resolve({id:"reply-1", recipient:"agent"});}});
  }};
vm.createContext(context);
vm.runInContext(SOURCE, context);
answerClick = clicks.find(fn => fn.toString().includes("payload.option"));
function key(value, target) {
  keydown({key:value, target:target || row, preventDefault(){this.defaultPrevented = true;}});
}
function newRow(door) { makeRow(door); }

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

newRow("one-way");
key("Enter");
assert.strictEqual(sends.length, 1, "one-way Enter alone sent the recommendation");
assert.ok(result.textContent.includes("pick 1-9 first"), "one-way hint is missing");
tick(15000);
assert.strictEqual(sends.length, 1, "one-way hint armed a timer");
key("1"); key("Enter"); tick(15000);
assert.strictEqual(sends.length, 2, "one-way explicit digit plus Enter did not send");

newRow("");
key("2"); key("Enter"); key("z"); tick(15000);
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
key("1"); key("Enter"); pagehide();
assert.deepStrictEqual(sends[3], {label:"Allow deploy", keepalive:true}, "pagehide did not flush with keepalive");
tick(15000);
assert.strictEqual(sends.length, 4, "pagehide and the timer both sent");

// Replacing the view keeps the persistent content listener alive.
inbox = {dataset:{writeToken:"token"}, querySelectorAll(){return [this.row];},
  contains(candidate){return candidate === this.row;},
  addEventListener(){throw new Error("replacement view was rebound");}};
newRow("");
key("1"); key("Enter"); tick(15000);
assert.strictEqual(sends.length, 5, "replacement view lost the keyboard listener");

newRow("");
const editable = {closest(selector){return selector.includes("input") ? this : null;}};
key("2", editable); key("Enter", editable); tick(15000);
assert.strictEqual(sends.length, 5, "editable text triggered a keyboard answer");
console.log("Inbox keyboard answer flow passed");
`
	harness = strings.Replace(harness, "SOURCE", strconv.Quote(block), 1)
	cmd := exec.Command(node, "-e", harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Inbox keyboard answer flow: %v\n%s", err, out)
	}
}
