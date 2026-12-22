package board

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestWorkPanelsRetroAndRulesRenderRealData(t *testing.T) {
	// Observed defect agent-message-queue-ltez: the template writes the "+" of a numeric zone name as &#43;.
	old := time.Local
	time.Local = time.FixedZone("+14", 14*60*60)
	t.Cleanup(func() { time.Local = old })
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	slot := time.Date(2026, 12, 6, 6, 30, 0, 0, time.Local)
	m := Model{GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), RetroRunEnabled: true,
		Historical: []Card{{ID: "done-1", Title: "Finished work"}},
		Retro: &RetroScheduleData{LastSlot: &slot, RanAt: now, View: &RetroView{
			Requests:  3,
			OwnerWait: &RetroOwnerWait{Items: 2, Seconds: 600},
			Seats:     []RetroSeat{{Session: "alpha", Handle: "coder", Requests: 3, Open: 1, Replied: 2, Closed: 2, FirstReplyMedian: 60, FirstReplyMax: 120, DoneMedian: 300, DoneMax: 600, FollowUps: 1}},
		}, AskRoutes: []RetroAskRouteSeat{{Session: "alpha", Handle: "coder", AMQQuestions: 2, DialogQuestions: 1}}},
		ToolPermissions: &ToolPermissions{Items: []ToolPermission{{ID: "p1", Pattern: "git push", Project: "alpha", Risk: "high", Answer: ToolPermissionRuleWritten, LastSeen: now,
			Forget: &Action{Label: "Forget permission", Command: "amq permissions forget p1"}}}, Counts: map[ToolPermissionAnswer]int{ToolPermissionAll: 1, ToolPermissionRuleWritten: 1}},
	}
	var out strings.Builder
	if err := writeLiveHTML(&out, m, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for _, want := range []string{
		`href="#work"`, `href="#work/done"`, `href="#work/retro"`,
		`data-work-panel="board"`, `data-work-panel="done"`, `data-work-panel="retro"`,
		"Your average wait", "5 min", "coder", "1 min / 2 min", "Next: due now.", "every Sunday at 06:30", "How the last week went", ">2</strong> through AMQ", ">1</strong> left in chat",
		`data-retro-run`, "Tool permissions", "git push", "Rule written", "amq permissions forget p1",
		`data-permission-filter="rule"`, `data-permission-filter="blocked"`,
		// Review finding: PR #2767 review found raw Go time in Rules > Tool permissions.
		`datetime="2026-12-19T12:00:00Z">Dec 20, 02:00 &#43;14</time>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Work page lacks %q", want)
		}
	}
	start := strings.Index(html, `<section class="view view-flow"`)
	if start < 0 {
		t.Fatal("Work section is missing")
	}
	end := strings.Index(html[start:], ">")
	if end < 0 || !strings.Contains(html[start:start+end], `data-write-token="write-token"`) {
		t.Fatalf("Work opening tag has no write token: %s", html[start:start+end+1])
	}
	for _, panel := range []string{"board", "done", "retro"} {
		if strings.Contains(html, `data-work-panel="`+panel+`" hidden`) {
			t.Errorf("server hid Work %s without JavaScript", panel)
		}
	}
	for _, test := range []struct {
		name string
		zone *time.Location
		want string
	}{
		{name: "old Monday slot shows following Sunday", zone: time.UTC, want: "Dec 13, 06:30 UTC"},
		// Review finding: PR #2806 review found that the next run was computed in the schedule zone but printed in the machine zone.
		{name: "next run uses schedule zone", zone: time.FixedZone("JST", 9*3600), want: "Dec 13, 06:30 JST"},
	} {
		t.Run(test.name, func(t *testing.T) {
			slot := time.Date(2026, 12, 7, 6, 30, 0, 0, test.zone)
			lastSlot := slot.UTC()
			page := buildRetroPage(Model{Retro: &RetroScheduleData{LastSlot: &lastSlot}}, slot.Add(24*time.Hour), test.zone)
			if page.Next != test.want {
				t.Fatalf("Next = %q, want %q", page.Next, test.want)
			}
		})
	}
}

func TestWorkDoneKeepsHistoryLimit(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, Config: DefaultConfig()}
	for index := 0; index < viewLimit+5; index++ {
		m.Historical = append(m.Historical, Card{ID: fmt.Sprintf("done-%02d", index), Title: fmt.Sprintf("Task %02d", index), UpdatedAt: now.Add(time.Duration(index) * time.Minute)})
	}
	page := buildFlowPage(m, now, nil, func(string) string { return "inbox" })
	if len(page.Done) != viewLimit || !strings.Contains(page.DoneNote, "Showing the 25 most recently updated of 30 tasks") {
		t.Fatalf("Done rows = %d, note = %q", len(page.Done), page.DoneNote)
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), page.DoneNote) {
		t.Fatal("Done dropped its cap note")
	}
	if strings.Contains(out.String(), `<h3 class="row-title">Task 00</h3>`) {
		t.Fatal("Done rendered the oldest overflow card")
	}
}

func TestRetroRunScriptPostsAndReports(t *testing.T) {
	block := pageScriptBlock(t, "  async function runRetro", "\n  document.addEventListener(\"click\"")
	harness := `
const vm = require("vm");
(async function() {
  const result = {textContent:""};
  const view = {dataset:{writeToken:"token"}, querySelector(){return result;}};
  const button = {disabled:false, textContent:"Run now", closest(){return view;}};
  let called = null, checked = null;
  const context = {document:{addEventListener(){}}, check(automatic){checked = automatic;}, async fetch(url, request){called = {url, request}; return {ok:false, async json(){return {reason:"a retro run is in progress"};}};}};
  vm.createContext(context); vm.runInContext(SOURCE, context);
  await context.runRetro(button);
  if (!called || called.url !== "retro/run" || called.request.method !== "POST" || called.request.body !== "{}" || called.request.headers["X-AMQ-Write-Token"] !== "token") throw new Error("Run now used the wrong request");
  if (result.textContent !== "a retro run is in progress" || button.disabled || button.textContent !== "Run now" || checked !== false) throw new Error("Run now did not restore its result and button");
})().catch(error => { throw error; });
`
	runPageScript(t, harness, block)
}

func TestWorkAndPermissionScripts(t *testing.T) {
	block := pageScriptBlock(t, "  function syncWorkTabs", "\n  // A fragment names a view")
	harness := `
const vm = require("vm");
function panel(name) { return {dataset:{workPanel:name}, hidden:false}; }
function tab(name) { return {dataset:{workTab:name}, attrs:{}, setAttribute(k,v){this.attrs[k]=v;}, removeAttribute(k){delete this.attrs[k];}}; }
const panels = [panel("board"), panel("done"), panel("retro")], tabs = [tab("board"), tab("done"), tab("retro")];
const work = {dataset:{view:"work"}, querySelectorAll(selector){return selector === "[data-work-panel]" ? panels : tabs;}};
const permissionButtons = ["all", "rule"].map(kind => ({dataset:{permissionFilter:kind}, attrs:{}, setAttribute(k,v){this.attrs[k]=v;}}));
const permissionBar = {hidden:true, querySelectorAll(){return permissionButtons;}};
const permissionRows = [{dataset:{permissionKind:"rule"}, hidden:false}, {dataset:{permissionKind:"blocked"}, hidden:false}];
const permissionEmpty = {hidden:true};
const rules = {dataset:{view:"rules"}, querySelector(selector){if (selector === "[data-permission-filters]") return permissionBar; if (selector === "[data-permission-empty]") return permissionEmpty; return null;}, querySelectorAll(selector){return selector === "[data-permission-kind]" ? permissionRows : [];}};
const context = {window:{location:{hash:"#work/done"}}, document:{addEventListener(){}}};
vm.createContext(context); vm.runInContext(SOURCE, context);
[["#work",0],["#work/done",1],["#work/retro",2]].forEach(function(route){
  context.window.location.hash = route[0]; context.syncWorkTabs(work);
  panels.forEach(function(panel,index){if (panel.hidden !== (index !== route[1])) throw new Error("wrong Work panel for " + route[0]);});
});
context.applyPermissionFilter(rules, "rule");
if (permissionBar.hidden || permissionRows[0].hidden || !permissionRows[1].hidden || !permissionEmpty.hidden) throw new Error("permission filter hid the wrong rows");
`
	runPageScript(t, harness, block)
}
