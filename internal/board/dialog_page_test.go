package board

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// Permission Deny takes two clicks and every failed attempt clears confirmation.
func TestDialogDenyRequiresConfirmationAndClearsFailure(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the dialog-answer click handler")
	}
	raw, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(raw)
	start := strings.Index(source, "  var inbox = document.getElementById(\"view-inbox\");")
	end := strings.Index(source[start:], "\n  var states =")
	if start < 0 || end < 0 {
		t.Fatal("dialog script block not found")
	}
	block := "var restoreReplacedInbox = function () {};\n" + source[start:start+end]
	harness := `
const vm = require("vm");
const requests = [], clicks = [];
const dialogID = "d-0123456789abcdef0123456789abcdef";
const result = {textContent:"", classList:{toggle(){}}}, note = {textContent:""};
const controls = {hidden:true}, options = {hidden:false};
const row = {dataset:{dialogItem:"agent-dialog/" + dialogID, dialogDigest:"sha256:digest", dialogPermission:"true"},
  querySelector(s){return {".answer-result":result, ".answer-note":note, ".answer-controls":controls, ".options":options, ".own-words":null}[s] || null;},
  querySelectorAll(s){return s === ".options, .own-words" ? [options] : [];}};
const button = {dataset:{dialogDeny:"2",dialogChoice:"Deny"}, disabled:false, textContent:"Deny",
  setAttribute(){}, removeAttribute(){}, hasAttribute(name){return name === "data-dialog-deny";},
  closest(s){return s.includes("data-dialog-deny") ? this : s === "[data-dialog-item]" ? row : null;}};
const inbox = {dataset:{writeToken:"t"}, querySelectorAll(){return [];}};
const content = {addEventListener(name, fn){if(name === "click") clicks.push(fn);}, querySelectorAll(){return [row];}};
let failed = true;
const context = {writeToken:"t", confirmedAt:Date.now(), freshnessWindow:60, navigator:{onLine:true}, say(){},
  validActionId(){return true;}, newActionId(){return "A-01234567-abcdef012345";},
  document:{getElementById(s){return s === "view-inbox" ? inbox : s === "content" ? content : null;}},
  window:{setInterval(){}},
  async fetch(url, init){requests.push({url, init}); if(failed) return {status:500, ok:false, json:async()=>({})}; return {status:200, ok:true, json:async()=>({id:dialogID, ok:true})};}};
context.globalThis = context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(block) + ", context);\n" + `
(async function(){
  const answer = clicks.find(function(fn){return fn.toString().includes("dialog.answer") && fn.toString().includes("dialogDeny");});
  if (!answer) throw new Error("dialog denial click listener not found");
  await answer({target:button});
  if (requests.length !== 0 || row.dataset.dialogConfirm !== "2") throw new Error("first click did not only arm confirmation");
  await answer({target:button});
  if (requests.length !== 1) throw new Error("second click did not send");
  const payload = JSON.parse(requests[0].init.body);
  if (payload.action !== "dialog.answer" || payload.item !== "agent-dialog/" + dialogID || payload.expect !== "sha256:digest" || payload.option !== "2") throw new Error("wrong denial payload: " + JSON.stringify(payload));
  if (row.dataset.dialogConfirm !== undefined || row.dataset.delivery !== "unconfirmed" || button.textContent !== "Deny") throw new Error("failure did not clear confirmation and restore the label");
  await answer({target:button});
  if (requests.length !== 1 || row.dataset.dialogConfirm !== "2") throw new Error("first retry click sent a request");
  failed = false;
  await answer({target:button});
  if (requests.length !== 2 || row.dataset.delivery !== "sent" || !options.hidden || result.textContent !== "Answer recorded: Deny.") throw new Error("accepted denial did not close its controls and show its label");
  const ordinary = {dataset:{dialogOption:"1",dialogChoice:"Postgres"}, disabled:false, textContent:"Choose Postgres", setAttribute(){}, removeAttribute(){},
    closest(s){return s.includes("data-dialog-option") ? this : s === "[data-dialog-item]" ? row : null;}};
  delete row.dataset.delivery;
  context.confirmedAt = 0;
  await answer({target:ordinary});
  if (ordinary.textContent !== "Choose Postgres" || requests.length !== 2) throw new Error("stale question click changed its label or sent a request");
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-e", harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dialog-denial confirmation behavior: %v\n%s", err, out)
	}
}

// Review finding: the signed dialog control must use passkey flow without an ordinary hold.
func TestDialogSignedAllowUsesSignoffWithoutClientHold(t *testing.T) {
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
      var button = event.target.closest("[data-dialog-option],`)
	end := strings.Index(source[start:], "\n    content.addEventListener(\"click\", async function (event) {\n      var button = event.target.closest(\"[data-option],")
	if start < 0 || end < 0 {
		t.Fatal("dialog click block not found")
	}
	harness := `const assert = require("assert");
var click, signoffCalls = 0, holds = 0, fetches = 0, answerText = "";
var row = {dataset:{dialogItem:"agent-dialog/d-1",dialogDigest:"sha256:dialog"}, querySelectorAll(){return [{hidden:false}];}};
var button = {dataset:{dialogOption:"1",dialogChoice:"Allow once",dialogSignoff:"true"}, disabled:false, textContent:"Allow once",
  closest(selector){if (selector === "[data-dialog-item]") return row; return button;}, setAttribute(){}, removeAttribute(){}};
var content = {addEventListener(name, fn){if (name === "click") click = fn;}};
var confirmedAt = Date.now(), freshnessWindow = 60, writeToken = "token";
Object.defineProperty(globalThis, "navigator", {value:{onLine:true}, configurable:true});
var window = {amqInboxKeys:{holdThenSend(){holds++;}}};
var document = {body:{dataset:{answerHoldMs:"15000"}}};
function disable() {}
function stale() { return false; }
function result(target, text) { assert.strictEqual(target, row); answerText = text; }
function fetch() { fetches++; throw new Error("ordinary dialog POST reached"); }
async function signoff(target, payload) { signoffCalls++; assert.strictEqual(target, row); assert.strictEqual(payload.option, "1"); assert.strictEqual(payload.expect, "sha256:dialog"); return {response:{ok:true,status:200},reply:{id:"d-1",ok:true,replayed:true}}; }
` + source[start:start+end] + `
(async function () {
  await click({target:button});
  assert.strictEqual(signoffCalls, 1);
  assert.strictEqual(holds, 0);
  assert.strictEqual(fetches, 0);
  assert.strictEqual(answerText, "Already approved; nothing new was sent.");
  console.log("signed dialog uses passkey flow and reports exact replay");
})().catch(function (err) { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("signed dialog click: %v\n%s", err, output)
	}
}

func TestDialogUndoHoldPostsClickTimeDigestAfterRefresh(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the dialog undo hold")
	}
	raw, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := os.ReadFile("web/inbox_keys.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(raw)
	start := strings.Index(source, "  var inbox = document.getElementById(\"view-inbox\");")
	end := strings.Index(source[start:], "\n  var states =")
	if start < 0 || end < 0 {
		t.Fatal("dialog script block not found")
	}
	block := string(keys) + "\nvar restoreReplacedInbox = function () {};\n" + source[start:start+end]
	harness := `
const vm = require("vm");
const requests = [], listeners = {click:[], keydown:[], focusin:[]}, timers = new Map();
let nextTimer = 1;
const dialogID = "d-0123456789abcdef0123456789abcdef";
const result = {textContent:"", classList:{toggle(){}}}, note = {textContent:""};
const controls = {hidden:true, children:[], appendChild(line){this.children.push(line);}}, options = {hidden:false};
const row = {dataset:{dialogItem:"agent-dialog/" + dialogID, dialogDigest:"sha256:click-time"},
  querySelector(s){return {".answer-result":result, ".answer-note":note, ".answer-controls":controls, ".options":options, ".own-words":null}[s] || null;},
  querySelectorAll(s){return s === ".options, .own-words" ? [options] : [];},
  closest(s){return s === "[data-dialog-item]" ? this : null;}};
const button = {dataset:{dialogOption:"2",dialogChoice:"SQLite"}, disabled:false, textContent:"Choose SQLite",
  setAttribute(){}, removeAttribute(){}, closest(s){return s.includes("data-dialog-option") ? this : s === "[data-dialog-item]" ? row : null;}};
const denial = {dataset:{dialogDeny:"2",dialogChoice:"Deny"}, disabled:false, textContent:"Deny",
  setAttribute(){}, removeAttribute(){}, closest(s){return s.includes("data-dialog-deny") ? this : s === "[data-dialog-item]" ? row : null;}};
function element(tag) { return {tag:tag, dataset:{}, children:[], classList:{toggle(){}}, setAttribute(){},
  appendChild(child){this.children.push(child);}, remove(){this.removed = true;},
  closest(s){if (tag === "button" && s === "[data-undo-answer]") return this; if (tag === "button" && s === "[data-dialog-item]") return row; return null;}}; }
const inbox = {dataset:{writeToken:"t"}, querySelectorAll(){return [];}, contains(target){return target === row;}};
const content = {addEventListener(name, fn){if (listeners[name]) listeners[name].push(fn);}, querySelectorAll(){return [row];}};
const context = {writeToken:"t", confirmedAt:Date.now(), freshnessWindow:60, navigator:{onLine:true}, say(){},
  validActionId(){return true;}, newActionId(){return "A-01234567-abcdef012345";}, Event:function(type){this.type = type;},
  document:{body:{dataset:{answerHoldMs:"15000"}}, getElementById(s){return s === "view-inbox" ? inbox : s === "content" ? content : null;},
    createElement:element, createTextNode(text){return {textContent:text};}},
  window:{setInterval(){}, addEventListener(){}, dispatchEvent(){}, setTimeout(fn){const id = nextTimer++; timers.set(id, fn); return id;}, clearTimeout(id){timers.delete(id);}},
  async fetch(url, init){requests.push({url, init}); return {status:200, ok:true, json:async()=>({id:dialogID, ok:true})};}};
context.globalThis = context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(block) + ", context);\n" + `
(async function(){
  const answer = listeners.click.find(function(fn){return fn.toString().includes("dialog.answer");});
  async function settle(){for(let i=0;i<8;i++) await Promise.resolve();}
  function tick(){const pending = Array.from(timers.values()); timers.clear(); pending.forEach(function(fn){fn();});}
  function key(value){let prevented = false; listeners.keydown[0]({key:value, target:row, preventDefault(){prevented = true;}}); if(!prevented) throw new Error(value + " was not handled");}
  async function undoClick(){const line = controls.children[controls.children.length - 1]; const undo = line && line.children[1]; if(!undo) throw new Error("Undo button missing"); for(const fn of listeners.click) await fn({target:undo, preventDefault(){}});}

  await answer({target:button});
  if (requests.length !== 0 || row.dataset.delivery !== "holding") throw new Error("dialog answer did not wait in the undo hold");
  row.dataset.dialogDigest = "sha256:live-refresh";
  tick(); await settle();
  if (requests.length !== 1) throw new Error("held dialog answer did not send");
  const payload = JSON.parse(requests[0].init.body);
  if (payload.expect !== "sha256:click-time") throw new Error("POST did not use the click-time digest: " + JSON.stringify(payload));

  requests.length = 0; delete row.dataset.delivery; options.hidden = false;
  await answer({target:denial});
  await answer({target:denial});
  if (row.dataset.delivery !== "holding" || row.dataset.dialogConfirm !== undefined || denial.textContent !== "Deny") throw new Error("denial hold stayed armed");
  key("z"); tick(); await settle();
  if (requests.length !== 0 || row.dataset.delivery !== undefined || !result.textContent.includes("cancelled")) throw new Error("z did not cancel the dialog hold");
  await answer({target:denial});
  if (requests.length !== 0 || row.dataset.dialogConfirm !== "2") throw new Error("Undo left denial armed for one-click sending");
  await answer({target:denial});
  await undoClick(); tick(); await settle();
  if (requests.length !== 0 || row.dataset.delivery !== undefined) throw new Error("Undo button did not cancel the dialog hold");
  await answer({target:denial});
  if (requests.length !== 0 || row.dataset.dialogConfirm !== "2") throw new Error("button Undo left denial armed");
  await answer({target:denial});
  key("Escape"); tick(); await settle();
  if (requests.length !== 0 || row.dataset.delivery !== undefined) throw new Error("Escape did not cancel the dialog hold");
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-e", harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dialog undo-hold behavior: %v\n%s", err, out)
	}
}
