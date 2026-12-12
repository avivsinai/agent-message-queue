package board

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Review #2006: after a lost response, a stale view must retry the identical
// saved request rather than silently suppressing its saved-result lookup.
func TestOwnerSendAllowsIdenticalRetryAfterSnapshotGoesStale(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the owner-send submit handler")
	}
	js, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(js)
	start := strings.Index(source, "var writeAuthority =")
	if start < 0 {
		t.Fatal("shared owner-action script start not found")
	}
	end := strings.Index(source[start:], "\n  var inbox =")
	if end < 0 {
		t.Fatal("owner-send script block not found")
	}
	block := source[start : start+end]
	close := strings.LastIndex(block, "\n  }")
	if close < 0 {
		t.Fatal("owner-send script block has no closing brace")
	}
	block = block[:close] + "\n  globalThis.ownerSignature = signature;" + block[close:]
	harness := `
const vm = require("vm");
const requests = [], submissions = [], store = new Map();
const button = {dataset:{}, setAttribute(){}, removeAttribute(){}};
const text = {value:"lost response"}, kind = {value:"todo"};
const output = {textContent:"", classList:{toggle(){}}};
const check = {hidden:true, querySelector(s){ return s === "input" ? {value:""} : {dataset:{}}; }};
const form = {dataset:{handle:"worker", session:"", ownerSendMaxBytes:"65536", ownerSendLimit:"64 KiB"},
  addEventListener(){}, closest(selector){return selector === "[data-owner-send-form]" ? this : null;},
  querySelector(s) { return {"[data-owner-send-text]":text, "[data-owner-send-kind]":kind, "button[type=submit]":button, ".owner-send-result":output, ".check-thread":check}[s]; },
  querySelectorAll(){return [button, text, kind];}};
const context = {writeAuthority:{}, writeToken:"t", storageKey:"test", confirmedAt:0, freshnessWindow:60,
  TextEncoder, Date:{now(){return 24*60*60*1000;}}, say(){},
  document:{getElementById(){return null;}, querySelectorAll(){return [form];}, querySelector(s){return s === "[data-write-token]" ? context.writeAuthority : null;}, addEventListener(name, fn){if(name === "submit") submissions.push(fn);}},
  window:{sessionStorage:{getItem(k){return store.get(k) || null;}, setItem(k,v){store.set(k,v);}, removeItem(k){store.delete(k);}}},
  async fetch(url, init){requests.push({url, init}); throw new Error("lost connection");}};
context.globalThis = context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(block) + ", context);\n" + `
const id = "A-01234567-abcdef012345";
form.dataset.actionId = id;
form.dataset.draft = context.ownerSignature(form);
(async function(){
  const ownerSubmit = submissions.find(function(fn){return fn.toString().includes("form.dataset.ownerSendMaxBytes");});
  if (!ownerSubmit) throw new Error("owner-send submit listener not found");
  for (let i=0; i<2; i++) { await ownerSubmit({target:form, preventDefault(){}}); }
  if (requests.length !== 2) throw new Error("stale identical retries made " + requests.length + " requests, want 2");
  if (form.dataset.actionId !== id) throw new Error("a lost response lost the action id");
  for (const request of requests) {
    const payload = JSON.parse(request.init.body);
    if (payload.action_id !== id || payload.text !== text.value || payload.kind !== kind.value) throw new Error("retry changed its saved request");
  }
  kind.value = "question";
  await ownerSubmit({target:form, preventDefault(){}});
  if (requests.length !== 2) throw new Error("a changed stale draft bypassed freshness");
  if (form.dataset.actionId) throw new Error("a changed draft borrowed the saved action id");
  if (!output.textContent.includes("Update the published board")) throw new Error("a changed stale draft did not request an update");
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-e", harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("stale identical owner-send retry: %v\n%s", err, out)
	}
}

func TestOwnerSendPageOnlyBaseSeatForms(t *testing.T) {
	model := Model{BaseRoot: "/authenticated/base", GeneratedAt: time.Now(), PublishedAt: time.Now(), Stations: []Station{{Handle: "worker"}, {Session: "source", Handle: "worker"}}}
	floor := buildFloorPage(model, model.GeneratedAt)
	if len(floor.Sessions) != 2 || !floor.Sessions[0].Stations[0].OwnerSend || floor.Sessions[1].Stations[0].OwnerSend {
		t.Fatalf("computed owner-send eligibility: %+v", floor.Sessions)
	}
	var live strings.Builder
	if err := writeLiveHTML(&live, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	page := live.String()
	if strings.Count(page, "<form data-owner-send-form") != 1 {
		t.Fatal("base seat did not get the only live form")
	}
	for _, want := range []string{`data-session=""`, `data-handle="worker"`, "amq_context=", "amq send --me user --to worker --body -"} {
		if !strings.Contains(page, want) {
			t.Errorf("live page lacks %q", want)
		}
	}
	if strings.Contains(page, "/authenticated/base") || strings.Contains(page, "# Run from the project folder") {
		t.Fatal("live page exposed a root or mixed display text into the command")
	}
	var unauthenticated strings.Builder
	if err := WriteLiveHTML(&unauthenticated, model); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(unauthenticated.String(), "<form data-owner-send-form") {
		t.Fatal("page without write authority rendered a send form")
	}
	var static strings.Builder
	if err := WriteHTML(&static, model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(static.String(), "<form data-owner-send-form") || !strings.Contains(static.String(), "amq send --me user --to worker --body -") {
		t.Fatal("static page lost its copy fallback or gained live authority")
	}
	if strings.Contains(static.String(), "/authenticated/base") || strings.Contains(static.String(), "# Run from the project folder") {
		t.Fatal("static page exposed a root or mixed display text into the command")
	}
}

func TestOwnerActionHelpersHaveSharedScope(t *testing.T) {
	raw, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	guard := strings.Index(script, "if (writeAuthority) {")
	if guard < 0 {
		t.Fatal("owner-authority scope is missing")
	}
	// Sends, dispatch and tool approvals share this script scope. A
	// helper confined to one owner block cannot reserve an action in another.
	for _, helper := range []string{"function validActionId(", "function newActionId("} {
		at := strings.LastIndex(script, helper)
		if at < 0 || at > guard {
			t.Fatalf("%s must be available to every owner action, not only one owner block", helper)
		}
	}
}
