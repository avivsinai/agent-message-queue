package board

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestTeamLaunchPageClicksCloseAndResumeAndClassifiesResults(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise launch confirmation")
	}
	js, err := os.ReadFile("web/page.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(js)
	start := strings.Index(source, `function bindSessionLaunch(row)`)
	if start < 0 {
		t.Fatal("launch script start not found")
	}
	end := strings.Index(source[start:], "\n    function dispatchPayload(form)")
	if end < 0 {
		t.Fatal("launch script block not found")
	}
	script := `
function validActionId(id) { return typeof id === "string" && /^A-[0-9a-f]{8}-[0-9a-f]{12}$/.test(id); }
function newActionId() { return "A-00000001-0123456789ab"; }
` + freshScript(t) + strings.TrimSuffix(source[start:start+end], "\n  }")
	harness := `
const vm = require("vm");
function button(data) {
  return {dataset:data || {}, hidden:false, disabled:false, handlers:{}, value:"", textContent:"",
    addEventListener(name, fn) { this.handlers[name] = fn; },
    setAttribute(){}, removeAttribute(){}, closest(selector) { return selector === "form" ? this : row; }};
}
const output = {textContent:"", classList:{toggle(){}}};
const launchCheck = button({launchCheck:""}); launchCheck.hidden = true;
const confirm = button(), close = button({"launchStart":"close.session", session:"vacant", generation:"generation-v"}), reopen = button({"launchStart":"resume.session", session:"vacant", generation:"generation-r"}), ask = button({askClose:"", session:"vacant", lead:"leader"});
close.textContent = "Close team"; reopen.textContent = "Resume team";
let askAvailable = false;
const row = {
  dataset:{session:"vacant", closeOutcome:"would_close"},
  querySelector(selector) { return selector === ".session-launch-result" ? output : selector === "[data-launch-check]" ? launchCheck : selector === "[data-ask-close]" && askAvailable ? ask : null; },
  querySelectorAll(selector) {
    return selector === "[data-launch-start]" ? [close, reopen] : selector === "[data-confirm-close]" ? [confirm] : selector === "button:not(.copy)" ? [close, reopen, ask] : [];
  }
};
const requests = [], saved = [], removed = [], stored = new Map();
const context = {writeToken:"token", say(){}, saySync(){},
  confirmedAt:Date.now(), freshnessWindow:60, storageKey:"test",
  document:{querySelectorAll(){return [row];}, createElement(){return button();}},
  check(automatic){context.checkAutomatic=automatic; context.confirmationMessage=output.textContent; return Promise.resolve();},
  window:{sessionStorage:{getItem(k){return stored.get(k) || null;},setItem(k,v){stored.set(k,v);saved.push([k,v]);},removeItem(k){stored.delete(k);removed.push(k);}},location:{reload(){throw new Error("test stopped before reload");}}},
  async fetch(url, init) { requests.push({url, init}); return {ok:true, json:async() => context.reply}; }
};
context.globalThis = context;
vm.createContext(context);
vm.runInContext(SCRIPT, context);
(async function() {
  let startRemovals = removed.length;
  stored.set("test:close-ask:vacant", "A-00000002-0123456789ab");
  context.reply = {id:"close-1", outcome:"closed"};
  await close.handlers.click();
  if (requests.length || !/Confirm to continue/.test(output.textContent) || !/^Confirm close team$/.test(close.textContent)) throw new Error("Close did not request confirmation");
  await close.handlers.click();
  if (requests.length !== 1 || !/^Confirm close team$/.test(close.textContent)) throw new Error("Close did not retain its confirmation while executing");
  if (removed.length !== startRemovals + 1) throw new Error("confirmed Close did not clear the saved close request without Ask rendered");
  let body = JSON.parse(requests[0].init.body);
  if (body.action !== "close.session" || body.session !== "vacant" || body.generation !== "generation-v" || !/^A-[0-9a-f]{8}-[0-9a-f]{12}$/.test(body.action_id)) throw new Error("bad Close payload: " + JSON.stringify(body));
  startRemovals = removed.length;
  context.reply = {id:"resume-1", outcome:"reopened"};
  await reopen.handlers.click();
  await reopen.handlers.click();
  body = JSON.parse(requests[1].init.body);
  if (body.action !== "resume.session" || body.generation !== "generation-r") throw new Error("bad Resume payload");
  if (context.checkAutomatic !== false || !/Resume confirmed/.test(context.confirmationMessage) || !/publication arrives/.test(output.textContent)) throw new Error("Resume result used the Close label or skipped the normal update check");
  if (stored.get("test:close-ask:vacant") || removed.length !== startRemovals + 1) throw new Error("confirmed Resume did not clear the saved close request without Ask rendered");
  // Review finding: an out-of-date page said "Update the published board",
  // but the page has no such control.
  context.confirmedAt = 0;
  await reopen.handlers.click();
  if (requests.length !== 2 || output.textContent !== "Reload the page before you close or resume this team.") throw new Error("Resume on an out-of-date page says " + JSON.stringify(output.textContent));
  context.confirmedAt = Date.now();
  stored.set("test:close-ask:vacant", "A-00000003-0123456789ab");
  row.dataset.closeOutcome = "already_closed";
  output.textContent = "";
  vm.runInContext(RENDER_SCRIPT, context);
  if (stored.get("test:close-ask:vacant")) throw new Error("rendering a closed session did not clear a prior close request");
  askAvailable = true;
  row.dataset.closeOutcome = "action_required";
  ask.disabled = false;
  delete row.dataset.waiting;
  vm.runInContext(RENDER_SCRIPT, context);
  if (ask.disabled || row.dataset.waiting || /Waiting for the team to exit/.test(output.textContent)) throw new Error("old close request disabled Ask after Close and Reopen");
  context.confirmedAt = 0;
  await ask.handlers.click();
  if (requests.length !== 2 || output.textContent !== "Reload the page before asking the team lead.") throw new Error("Ask on an out-of-date page says " + JSON.stringify(output.textContent));
  context.confirmedAt = Date.now();
  context.reply = {reason:"refused"};
  ask.dataset.stopWarning = "Codex seats get a stop signal. Text typed but not sent is lost.";
  await ask.handlers.click();
  if (requests.length !== 2 || !output.textContent.includes(ask.dataset.stopWarning)) throw new Error("Ask did not warn before sending the request");
  await ask.handlers.click();
  if (saved.length || row.dataset.waiting) throw new Error("refused Ask was saved as a sent handoff");
  context.reply = {id:"ask-1", outcome:"sent"};
  await ask.handlers.click();
  body = JSON.parse(requests[2].init.body);
  if (body.action !== "send.handle" || body.handle !== "leader" || body.session !== "vacant" || !/every coder/.test(body.text) || !/lead seat yourself/.test(body.text) || !/Tell user/.test(body.text)) throw new Error("bad lead handoff: " + JSON.stringify(body));
  if (saved.length !== 1 || saved[0][1] !== body.action_id || !/Waiting for the team to exit/.test(output.textContent)) throw new Error("confirmed Ask was not saved or did not report waiting for the team");
  row.dataset.waiting = ""; close.disabled = false;
  context.reply = {reason:"generation_changed"};
  await close.handlers.click();
  if (!/Not changed: generation_changed/.test(output.textContent) || /unconfirmed/.test(output.textContent)) throw new Error("reported refusal was called uncertain");
  context.reply = {indeterminate:true, check_thread:CHECK_COMMAND};
  await close.handlers.click();
  if (!/State is unconfirmed/.test(output.textContent) || !row.dataset.blocked) throw new Error("uncertain execution enabled automatic retry");
  // The page names no command: the check command the board sent is only on
  // the Copy button.
  if (/amq /.test(output.textContent) || launchCheck.hidden || launchCheck.disabled || launchCheck.dataset.command !== CHECK_COMMAND) throw new Error("unconfirmed close showed a command or no usable Copy button: " + output.textContent);
})().catch(err => { console.error(err); process.exit(1); });
`
	// The board answers an unconfirmed close with the session list command
	// routed to the project, not the bare fallback in the script.
	check, ok := SessionList("/base", "vacant")
	if !ok || check.Command == "amq session list --json" {
		t.Fatalf("session list check = %+v", check)
	}
	harness = strings.ReplaceAll(harness, "CHECK_COMMAND", strconv.Quote(check.Command))
	harness = strings.ReplaceAll(harness, "RENDER_SCRIPT", strconv.Quote(script))
	harness = strings.Replace(harness, "SCRIPT", strconv.Quote(script), 1)
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("launch confirmation: %v\n%s", err, out)
	}
}
