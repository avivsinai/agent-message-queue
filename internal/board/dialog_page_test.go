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

func TestDialogUndoHoldPostsClickTimeDigestAfterRefresh(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the dialog undo hold")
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
const row = {dataset:{dialogItem:"agent-dialog/" + dialogID, dialogDigest:"sha256:click-time"},
  querySelector(s){return {".answer-result":result, ".answer-note":note, ".answer-controls":controls, ".options":options, ".own-words":null}[s] || null;},
  querySelectorAll(s){return s === ".options, .own-words" ? [options] : [];}};
const button = {dataset:{dialogOption:"2",dialogChoice:"SQLite"}, disabled:false, textContent:"Choose SQLite",
  setAttribute(){}, removeAttribute(){}, closest(s){return s.includes("data-dialog-option") ? this : s === "[data-dialog-item]" ? row : null;}};
const inbox = {dataset:{writeToken:"t"}, querySelectorAll(){return [];}};
const content = {addEventListener(name, fn){if(name === "click") clicks.push(fn);}, querySelectorAll(){return [row];}};
let held;
const context = {writeToken:"t", confirmedAt:Date.now(), freshnessWindow:60, navigator:{onLine:true}, say(){},
  validActionId(){return true;}, newActionId(){return "A-01234567-abcdef012345";},
  document:{body:{dataset:{answerHoldMs:"15000"}}, getElementById(s){return s === "view-inbox" ? inbox : s === "content" ? content : null;}},
  window:{setInterval(){}, amqInboxKeys:{holdThenSend(r, ms, send){held = send;}}},
  async fetch(url, init){requests.push({url, init}); return {status:200, ok:true, json:async()=>({id:dialogID, ok:true})};}};
context.globalThis = context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(block) + ", context);\n" + `
(async function(){
  const answer = clicks.find(function(fn){return fn.toString().includes("dialog.answer");});
  await answer({target:button});
  if (requests.length !== 0 || !held) throw new Error("dialog answer did not wait in the undo hold");
  row.dataset.dialogDigest = "sha256:live-refresh";
  await held(false);
  if (requests.length !== 1) throw new Error("held dialog answer did not send");
  const payload = JSON.parse(requests[0].init.body);
  if (payload.expect !== "sha256:click-time") throw new Error("POST did not use the click-time digest: " + JSON.stringify(payload));
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-e", harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dialog undo-hold digest behavior: %v\n%s", err, out)
	}
}
