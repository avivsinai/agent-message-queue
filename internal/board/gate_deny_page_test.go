package board

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestGateDenyRequiresConfirmationAndReusesJournalID(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the tool-denial click handler")
	}
	raw, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(raw)
	start := strings.Index(source, "  var inbox = document.getElementById(\"view-inbox\");")
	end := strings.Index(source[start:], "\n  var states =")
	if start < 0 || end < 0 {
		t.Fatal("tool-denial script block not found")
	}
	block := "var restoreReplacedInbox = function () {};\n" + source[start:start+end]
	harness := `
const vm = require("vm");
const requests = [], clicks = [];
const id = "A-01234567-abcdef012345";
const requestID = "g-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const result = {textContent:"", classList:{toggle(){}}}, note = {textContent:""};
const controls = {hidden:true}, actions = {hidden:false};
const row = {dataset:{toolApproval:requestID},
  querySelector(s){const leaf = s.split(" ").pop(); return {".answer-result":result, ".answer-note":note, ".answer-controls":controls, ".gate-actions":actions, ".owner-actions":null}[leaf] || null;},
  querySelectorAll(){return [];}};
const button = {dataset:{gateAction:"gate.deny"}, disabled:false, textContent:"Deny this tool call",
  setAttribute(){}, removeAttribute(){}, closest(s){return s === "[data-gate-action]" ? this : s === "[data-tool-approval]" ? row : null;}};
const inbox = {dataset:{writeToken:"t"}, querySelectorAll(){return [];}};
const content = {addEventListener(name, fn){if(name === "click") clicks.push(fn);}, querySelectorAll(){return [row];}};
let failed = true;
const context = {writeToken:"t", confirmedAt:Date.now(), freshnessWindow:60, navigator:{onLine:true}, say(){},
  validActionId(value){return value === id;}, newActionId(){return id;},
  document:{getElementById(s){return s === "view-inbox" ? inbox : s === "content" ? content : null;}},
  window:{setInterval(){}},
  async fetch(url, init){requests.push({url, init}); if(failed) return {status:500, ok:false, json:async()=>({})}; return {status:200, ok:true, json:async()=>({id:requestID})};}};
context.globalThis = context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(block) + ", context);\n" + `
(async function(){
  const deny = clicks.find(function(fn){return fn.toString().includes("gate.deny");});
  if (!deny) throw new Error("denial click listener not found");
  await deny({target:button});
  if (requests.length !== 0 || row.dataset.gateConfirm !== "gate.deny") throw new Error("first click did not only arm confirmation");
  await deny({target:button});
  if (requests.length !== 1 || JSON.parse(requests[0].init.body).action_id !== id) throw new Error("second click did not send the reserved journal id");
  if (row.dataset.gateConfirm !== undefined || row.dataset.delivery !== "unconfirmed") throw new Error("failure did not require confirmation again");
  await deny({target:button});
  if (requests.length !== 1 || row.dataset.gateConfirm !== "gate.deny") throw new Error("first retry click sent a request");
  failed = false;
  await deny({target:button});
  if (requests.length !== 2 || JSON.parse(requests[1].init.body).action_id !== id) throw new Error("confirmed retry changed its journal id");
  if (row.dataset.delivery !== "sent" || !actions.hidden) throw new Error("accepted denial did not close its controls");
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tool-denial confirmation behavior: %v\n%s", err, out)
	}
}
