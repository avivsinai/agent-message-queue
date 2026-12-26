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
const digest = "b".repeat(64);
const target = {value:"fast", disabled:false, selectedIndex:0, options:[{text:"Opus 4.5 \u00b7 Sonnet 4.5"}]};
const button = {disabled:false, setAttribute(){}, removeAttribute(){}};
const output = {hidden:true, textContent:"", classList:{toggle(){}}};
const retry = {hidden:true, closest(s){return s === "[data-model-change-retry]" ? retry : s === "[data-model-change-area]" ? cell : null;}};
const trustText = {rows:[], focus(){}, set textContent(value){this.rows = [];}, appendChild(row){this.rows.push(row);}}, trustModel = {textContent:""}, confirmButton = {disabled:false, setAttribute(){}, removeAttribute(){},
  closest(s){return s === "[data-model-trust-confirm]" ? this : s === "[data-model-change-area]" ? cell : null;}};
const trustBox = {hidden:true, querySelector(s){return s === "[data-model-trust-text]" ? trustText : s === "[data-model-trust-model]" ? trustModel : null;}};
const saved = {hidden:false};
const cell = {querySelectorAll(){return [button, target, confirmButton];}, querySelector(s){return s === "[data-model-saved-request]" ? saved : s === "[data-model-trust]" ? trustBox : s === "[data-model-trust-text]" ? trustText : s === "[data-model-trust-confirm]" ? confirmButton : s === "[data-model-change-result]" ? output : s === "[data-model-change-retry]" ? retry : s === "form[data-model-change]" ? form : null;}};
const form = {dataset:{session:"source", handle:"coder", currentModel:"opus", viewCurrentModel:"opus", generation:"01a4655d-6b95-4538-8fba-9cb388c5a059"},
  closest(s){return s === "form[data-model-change]" ? this : s === "[data-model-change-area]" ? cell : null;},
  querySelector(s){return s === "[data-model-target]" ? target : s === "[type=submit]" ? button : null;},
  querySelectorAll(){return [button, target];}};
// Review finding: the Teams page has no table row around the button, so a click
// threw before the panel opened.
const panel = {hidden:true, querySelector(s){return s === "form[data-model-change]" ? form : null;}};
const open = {id:"toggle", setAttribute(){}, getAttribute(){return "panel";}, closest(s){return s === "[data-model-change-open]" ? this : null;}};
target.focus = function(){};
const context = {writeAuthority:{dataset:{writeToken:"t"}}, writeToken:"t", storageKey:"test", confirmedAt:24*60*60*1000, freshnessWindow:60,
  TextEncoder, Date:{now(){return 24*60*60*1000;}}, say(){},
  crypto:{getRandomValues(values){randomByte++; values.fill(randomByte); return values;}},
  document:{getElementById(id){return id === "panel" ? panel : id.endsWith("--toggle") ? open : null;}, createElement(tag){if (tag !== "span") throw new Error("unexpected " + tag); return {};},
    querySelector(s){return s === "[data-write-token]" ? context.writeAuthority : null;},
    querySelectorAll(s){return s === "form[data-model-change]" ? [form] : [];},
    addEventListener(name, fn){if(name === "submit") submissions.push(fn); if(name === "click") clicks.push(fn);}},
  window:{sessionStorage:{getItem(k){return store.get(k) || null;}, setItem(k,v){store.set(k,v);}, removeItem(k){store.delete(k);}}},
  async fetch(url, init){
    requests.push({url, init});
    if (mode === "lost") throw new Error("lost connection");
    if (mode === "sent") return {ok:true, json:async()=>({id:"msg-7f3a", recipient:"lead"})};
    if (mode === "trust") return {ok:false, json:async()=>({reason:"The launch settings need your confirmation.", payload:{trust_digest:"sha256:" + digest, trust_plan:"private prompt <b>\n\nlast\n"}})};
    if (mode === "unknown") return {ok:false, json:async()=>({indeterminate:true, reason:"Inspect replacement journal jr-1 before retrying."})};
    return {ok:false, json:async()=>({reason:"This seat is busy. Wait, then retry."})};
  }};
context.globalThis = context;
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(helpers+block) + ", context);\n" + `
(async function(){
  clicks.find(function(fn){return fn.toString().includes("data-model-change-open");})({target:open});
  if (panel.hidden || form.hidden) throw new Error("Change model did not open the panel");
  const submit = submissions.find(function(fn){return fn.toString().includes("requestModelChange");});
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
  // The confirmation is a new action for the text on the screen, and a retry
  // after a lost response sends the same action again.
  await retryClick({target:retry, preventDefault(){}});
  mode = "trust";
  await submit({target:form, preventDefault(){}});
  if (trustBox.hidden || JSON.stringify(trustText.rows.map(function(row){return row.textContent;})) !== JSON.stringify(["private prompt <b>\n", "\n", "last\n"])) throw new Error("refusal did not show each line of the launch settings as its own row");
  if (!saved.hidden) throw new Error("the saved refusal contradicts the open question");
  if ([...store.values()].join().includes("private prompt")) throw new Error("browser storage holds the launch settings");
  const confirm = clicks.find(function(fn){return fn.toString().includes("data-model-trust-confirm");});
  mode = "lost";
  await confirm({target:confirmButton});
  await confirm({target:confirmButton});
  const [asked, confirmed, again] = requests.slice(-3).map(function(request){return JSON.parse(request.init.body);});
  if (asked.payload || confirmed.action_id === asked.action_id || JSON.stringify(again) !== JSON.stringify(confirmed) ||
      confirmed.model !== "fast" || confirmed.payload !== JSON.stringify({version:1, trust_digest:"sha256:" + digest})) {
    throw new Error("wrong confirmation: " + JSON.stringify([asked, confirmed, again]));
  }
  target.value = "slow";
  await confirm({target:confirmButton});
  if (!trustBox.hidden || requests.length !== 9) throw new Error("the confirmation of one model was used for another model");
  mode = "sent";
  await submit({target:form, preventDefault(){}});
  if (output.textContent !== "Replaced with Opus 4.5 for lead. The saved conversation resumed; reported model IDs confirm the running model.") {
    throw new Error("a sent change does not name the model in plain words, or shows a message id: " + output.textContent);
  }
  // Review finding: an out-of-date page said "Update the published board",
  // but the page has no such control. A reload keeps the chosen model.
  context.confirmedAt = 0;
  const sentCount = requests.length;
  await submit({target:form, preventDefault(){}});
  if (requests.length !== sentCount || output.textContent !== "Reload the page first. The page keeps your chosen model.") throw new Error("a change on an out-of-date page says " + JSON.stringify(output.textContent));
  if (JSON.parse(store.get("test:model:source/coder")).target !== target.value) throw new Error("the chosen model is not kept for the reload");
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("model-change page behavior: %v\n%s", err, out)
	}
}
