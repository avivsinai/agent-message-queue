package board

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestAwayControlsSubmitOwnerActions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the away control")
	}
	raw, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(raw)
	start := strings.Index(source, "  var inbox =")
	if start < 0 {
		t.Fatal("away script start not found")
	}
	end := strings.Index(source[start:], "\n    var auditChoices")
	if end < 0 {
		t.Fatal("away script end not found")
	}
	block := source[start:start+end] + "\n    globalThis.restoreAway = restoreAwayControls;\n  }\n"
	harness := `
const vm = require("vm");
const requests = [];
const startButton = {hidden:true, dataset:{}, listeners:{}, hasAttribute(name){return name === "data-away-start";}, addEventListener(name, fn){this.listeners[name]=fn;}};
const returnButton = {hidden:true, dataset:{awayId:"period-server-id"}, listeners:{}, hasAttribute(name){return name === "data-away-return";}, addEventListener(name, fn){this.listeners[name]=fn;}};
const startField = {value:""}, untilField = {value:""};
const result = {textContent:"", classList:{toggle(){}}};
const inbox = {dataset:{writeToken:"token"}, querySelector(selector){
  return {"[data-away-start]":startButton, "[data-away-return]":returnButton,
    "[data-away-start-at]":startField, "[data-away-until]":untilField}[selector] || null;
}, querySelectorAll(){return [result];}};
const context = {writeToken:"token", confirmedAt:Date.now(), freshnessWindow:60, say(){},
  document:{getElementById(id){return id === "view-inbox" ? inbox : null;}},
  window:{location:{reload(){context.reloads++;}}}, reloads:0,
  async fetch(url, init){requests.push({url, init});return {ok:true, json:async()=>({ok:true})};}};
context.globalThis = context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(block) + ", context);\n" + `
(async function(){
  if (startButton.hidden || !startField.value || !untilField.value) throw new Error("away defaults were not revealed");
  if (startField.defaultValue !== startField.value || untilField.defaultValue !== untilField.value) throw new Error("script-filled away fields looked edited");
  context.restoreAway();
  if (startButton.listeners.click === undefined) throw new Error("away click was not bound");
  startButton.listeners.click();
  await new Promise(resolve => setImmediate(resolve));
  if (requests.length !== 1) throw new Error("refresh rebound the away click");
  const request = requests[0], action = JSON.parse(request.init.body);
  if (request.url !== "actions" || request.init.headers["X-AMQ-Write-Token"] !== "token") throw new Error("wrong owner request");
  if (action.action !== "away.start") throw new Error("wrong away action");
  const payload = JSON.parse(action.payload);
  if (!Date.parse(payload.started_at) || !Date.parse(payload.until)) throw new Error("invalid away timestamps");
  if (context.reloads !== 1) throw new Error("committed away action did not reload");
  returnButton.listeners.click();
  await new Promise(resolve => setImmediate(resolve));
  if (requests.length !== 2) throw new Error("return control did not submit");
  const returnAction = JSON.parse(requests[1].init.body), expected = JSON.parse(returnAction.payload);
  if (returnAction.action !== "away.return" || expected.id !== returnButton.dataset.awayId) throw new Error("return did not bind the rendered period id");
  if (context.reloads !== 2) throw new Error("committed return action did not reload");
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("away start control: %v\n%s", err, out)
	}
}
