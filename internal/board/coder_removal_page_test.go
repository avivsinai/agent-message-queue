package board

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTeamRemoveCoderControlVisibility(t *testing.T) {
	now := time.Now()
	view := TeamViewPage{Sessions: []TeamSessionPage{{
		Session: "alpha", ID: "team/alpha", Name: "alpha", OwnerSendSession: "alpha", OwnerSendHandle: "captain",
		Agents: []teamAgentFace{{Handle: "captain", Role: "lead"}, {Handle: "coder-1", Role: "coder"}, {Handle: "advisor", Role: "consultant"}},
	}}}
	model := Model{TeamPage: view, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig()}
	var live strings.Builder
	if err := writeLiveHTML(&live, model, "fixture-write-authority", ""); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(live.String(), `data-coder-remove data-session="alpha"`); got != 1 {
		t.Fatalf("coder removal controls = %d", got)
	}
	for _, want := range []string{`Ask to remove coder-1`, `data-coder-remove-result`, `Use Ask to remove coder-1 to check the request, then read the team conversation for the answer.`, `data-coder-remove-retry`} {
		if !strings.Contains(live.String(), want) {
			t.Errorf("live Team lacks %q", want)
		}
	}
	if strings.Contains(live.String(), `data-coder-remove data-session="alpha" data-handle="advisor"`) || strings.Contains(live.String(), `data-coder-remove data-session="alpha" data-handle="captain"`) {
		t.Fatal("consultant or lead received a removal control")
	}
	var pinned strings.Builder
	if err := writeLiveHTML(&pinned, model, "fixture-write-authority", "seat-pinned owner"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(pinned.String(), "data-coder-remove data-session") {
		t.Fatal("seat-pinned board received a removal control")
	}
	var static strings.Builder
	if err := WriteHTML(&static, model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(static.String(), "data-coder-remove data-session") {
		t.Fatal("static page received a removal control")
	}
}

func TestCoderRemovalScriptUsesFixedPayloadAndSavedAttempt(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the coder-removal click handler")
	}
	js, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(js)
	helperStart := strings.Index(source, "function validActionId(")
	// The helpers end where the owner-action listeners start.
	helperEnd := helperStart + strings.Index(source[helperStart:], "\n  if (writeAuthority) {")
	if helperStart < 0 || helperEnd < helperStart {
		t.Fatal("shared owner-action helpers not found")
	}
	helpers := source[helperStart:helperEnd]
	start := strings.Index(source, "if (writeAuthority) {")
	if start < 0 {
		t.Fatal("owner-action script start not found")
	}
	end := strings.Index(source[start:], "\n  // The Inbox answer controls start once")
	if end < 0 {
		t.Fatal("owner-action script block not found")
	}
	block := source[start : start+end]
	close := strings.LastIndex(block, "\n  }")
	if close < 0 {
		t.Fatal("owner-action script has no closing brace")
	}
	block = block[:close] + "\n  }"
	harness := `
const vm = require("vm");
const requests = [], clicks = [], store = new Map();
const id = "A-01234567-abcdef012345";
const output = {hidden:true, textContent:"", classList:{toggle(){}}};
const thread = {hidden:true, dataset:{}};
const retry = {hidden:true, closest(s){return s === "[data-coder-remove-retry]" ? this : s === ".team-agent" ? agent : null;}};
const area = {querySelector(s){return s === "[data-coder-remove-result]" ? output : s === "[data-coder-remove-thread]" ? thread : retry;}};
const agent = {querySelector(s){return s === "[data-coder-remove-area]" ? area : s === "[data-coder-remove]" ? button : output;}};
const button = {dataset:{session:"source", handle:"coder-1"}, disabled:false,
  setAttribute(){}, removeAttribute(){}, focus(){},
  closest(s){return s === "[data-coder-remove]" ? this : s === ".team-agent" ? agent : null;}};
const key = "test:remove-coder:source/coder-1";
store.set(key, id);
let mode = "sent";
const context = {writeAuthority:{}, writeToken:"t", storageKey:"test", confirmedAt:24*60*60*1000, freshnessWindow:60,
  TextEncoder, Date:{now(){return 24*60*60*1000;}}, say(){},
  document:{querySelectorAll(s){return s === "[data-coder-remove]" ? [button] : [];},
    addEventListener(name, fn){if(name === "click") clicks.push(fn);}},
  window:{sessionStorage:{getItem(k){return store.get(k) || null;}, setItem(k,v){store.set(k,v);}, removeItem(k){store.delete(k);}}},
  async fetch(url, init){
    requests.push({url, init});
    if (mode === "sent" || mode === "replayed") return {ok:true, json:async()=>({id:"message-1", recipient:"source-lead", thread:"p2p/source-lead__user", replayed:mode === "replayed"})};
    return {ok:false, json:async()=>({indeterminate:true, thread:"p2p/source-lead__user"})};
  }};
context.globalThis = context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(freshScript(t)+helpers+block) + ", context);\n" + `
(async function(){
  if (button.dataset.actionId !== id) throw new Error("saved action id was not restored");
  await clicks[clicks.length - 1]({target:button, preventDefault(){}});
  if (requests.length !== 1) throw new Error("successful request did not dispatch once");
  const payload = JSON.parse(requests[0].init.body);
  const keys = Object.keys(payload).sort().join(",");
  if (keys !== "action,action_id,handle,kind,session") throw new Error("payload has client-controlled fields: " + keys);
  if (payload.action !== "team.coder.remove.request" || payload.action_id !== id || payload.kind !== "question") throw new Error("wrong removal payload");
  if (button.dataset.actionId || store.has(key)) throw new Error("successful result did not clear the saved attempt");
  if (thread.dataset.command !== undefined) throw new Error("the thread instruction retained a command");
  button.dataset.actionId = id;
  mode = "replayed";
  await clicks[clicks.length - 1]({target:button, preventDefault(){}});
  if (requests.length !== 2 || !output.textContent.includes("saved result")) throw new Error("replayed result is not visible inline");
  button.dataset.actionId = id;
  context.confirmedAt = 0;
  mode = "indeterminate";
  await clicks[clicks.length - 1]({target:button, preventDefault(){}});
  if (requests.length !== 3 || JSON.parse(requests[2].init.body).action_id !== id) throw new Error("indeterminate retry changed its id");
  if (button.dataset.actionId !== id || store.get(key) !== id) throw new Error("indeterminate result lost its saved id");
  if (output.hidden || !output.textContent.includes("Result unknown") || thread.hidden || retry.hidden) throw new Error("indeterminate result lacks inline recovery");
  await clicks[clicks.length - 1]({target:retry, preventDefault(){}});
  if (button.dataset.actionId || store.has(key)) throw new Error("Ask again did not clear the saved id");
  if (!retry.hidden || !output.hidden || requests.length !== 3) throw new Error("Ask again did not reset only the browser state");
  // Review finding: an out-of-date page said "Update the published board",
  // but the page has no such control.
  await clicks[clicks.length - 1]({target:button, preventDefault(){}});
  if (requests.length !== 3 || output.textContent !== "Reload the page before asking the team lead.") throw new Error("a new request on an out-of-date page says " + JSON.stringify(output.textContent));
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("coder-removal page behavior: %v\n%s", err, out)
	}
}
