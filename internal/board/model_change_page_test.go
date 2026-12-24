package board

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// Review finding: PR #2818 review: a definite refusal must not pin later
// clicks, an unknown result must show the launch remedy, and only Try again
// may clear an uncertain result's action id.
func TestModelChangeScriptRefusalStartsNewAttempt(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the model-change submit handler")
	}
	js, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(js)
	helperStart := strings.Index(source, "function validActionId(")
	start := strings.Index(source, "  if (writeAuthority) {")
	if helperStart < 0 || start < helperStart {
		t.Fatal("shared owner-action helpers not found")
	}
	freshStart := strings.Index(source, "  function fresh() {")
	freshEnd := strings.Index(source[max(freshStart, 0):], "\n  }\n")
	if freshStart < 0 || freshEnd < 0 {
		t.Fatal("freshness check not found")
	}
	helpers := source[freshStart:freshStart+freshEnd+5] + source[helperStart:start]
	end := strings.Index(source[start:], "\n  afterPageScripts(")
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
const requests = [], submissions = [], clicks = [], store = new Map();
let mode = "refused", randomByte = 0;
const target = {value:"fast", disabled:false, selectedIndex:0, options:[{text:"Opus 4.5 \u00b7 Sonnet 4.5"}]};
const button = {disabled:false, setAttribute(){}, removeAttribute(){}};
const output = {hidden:true, textContent:"", classList:{toggle(){}}};
const retry = {hidden:true, closest(s){return s === "[data-model-change-retry]" ? retry : s === "[data-model-change-area]" ? cell : null;}};
const cell = {querySelector(s){return s === "[data-model-change-result]" ? output : s === "[data-model-change-retry]" ? retry : s === "form[data-model-change]" ? form : null;}};
const form = {dataset:{session:"source", handle:"coder", currentModel:"opus", viewCurrentModel:"opus", generation:"01a4655d-6b95-4538-8fba-9cb388c5a059"},
  closest(s){return s === "form[data-model-change]" ? this : s === "[data-model-change-area]" ? cell : null;},
  querySelector(s){return s === "[data-model-target]" ? target : s === "[type=submit]" ? button : null;},
  querySelectorAll(){return [button, target];}};
const context = {writeAuthority:{dataset:{writeToken:"t"}}, writeToken:"t", storageKey:"test", confirmedAt:24*60*60*1000, freshnessWindow:60,
  TextEncoder, Date:{now(){return 24*60*60*1000;}}, say(){},
  crypto:{getRandomValues(values){randomByte++; values.fill(randomByte); return values;}},
  document:{getElementById(id){return id.endsWith("--toggle") ? {getAttribute(){return "panel";}, closest(){return {nextElementSibling:null};}} : null;}, createElement(){throw new Error("unexpected option");},
    querySelector(s){return s === "[data-write-token]" ? context.writeAuthority : null;},
    querySelectorAll(s){return s === "form[data-model-change]" ? [form] : [];},
    addEventListener(name, fn){if(name === "submit") submissions.push(fn); if(name === "click") clicks.push(fn);}},
  window:{sessionStorage:{getItem(k){return store.get(k) || null;}, setItem(k,v){store.set(k,v);}, removeItem(k){store.delete(k);}}},
  async fetch(url, init){
    requests.push({url, init});
    if (mode === "lost") throw new Error("lost connection");
    if (mode === "sent") return {ok:true, json:async()=>({id:"msg-7f3a", recipient:"lead"})};
    if (mode === "unknown") return {ok:false, json:async()=>({indeterminate:true, reason:"Inspect replacement journal jr-1 before retrying."})};
    return {ok:false, json:async()=>({reason:"This seat is busy. Wait, then retry."})};
  }};
context.globalThis = context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(helpers+block) + ", context);\n" + `
(async function(){
  const submit = submissions.find(function(fn){return fn.toString().includes("model.change.execute");});
  if (!submit) throw new Error("model-change submit listener not found");
  await submit({target:form, preventDefault(){}});
  await submit({target:form, preventDefault(){}});
  if (requests.length !== 2) throw new Error("refusals did not dispatch twice");
  const first = JSON.parse(requests[0].init.body).action_id;
  const second = JSON.parse(requests[1].init.body).action_id;
  if (first === second) throw new Error("definite refusal replayed action id " + first);
  mode = "unknown";
  await submit({target:form, preventDefault(){}});
  if (!output.textContent.includes("Inspect replacement journal jr-1 before retrying.") || output.textContent.includes("saved thread")) {
    throw new Error("unknown result hid the launch remedy: " + output.textContent);
  }
  const third = JSON.parse(requests[2].init.body).action_id;
  if (third === second) throw new Error("a new attempt after a refusal reused its action id");
  if (retry.hidden) throw new Error("uncertain result did not offer Try again");
  await submit({target:form, preventDefault(){}});
  if (JSON.parse(requests[3].init.body).action_id !== third) throw new Error("uncertain result cleared its action id without Try again");
  const retryClick = clicks.find(function(fn){return fn.toString().includes("data-model-change-retry");});
  if (!retryClick) throw new Error("Try again click listener not found");
  await retryClick({target:retry, preventDefault(){}});
  if (form.dataset.actionId) throw new Error("Try again kept the uncertain action id");
  mode = "unknown";
  await submit({target:form, preventDefault(){}});
  if (JSON.parse(requests[4].init.body).action_id === third) throw new Error("Try again did not start a new action id");
  mode = "lost";
  await submit({target:form, preventDefault(){}});
  if (output.textContent !== "No response. Retry the same id or try again; the board prevents a duplicate action.") {
    throw new Error("wrong execute no-response text: " + output.textContent);
  }
  if (JSON.parse(requests[5].init.body).action_id !== JSON.parse(requests[4].init.body).action_id) throw new Error("lost response changed its action id");
  mode = "sent";
  await submit({target:form, preventDefault(){}});
  if (output.textContent !== "Replaced with Opus 4.5 for lead. The saved conversation resumed; reported model IDs confirm the running model.") {
    throw new Error("a sent change does not name the model in plain words, or shows a message id: " + output.textContent);
  }
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("model-change page behavior: %v\n%s", err, out)
	}
}
