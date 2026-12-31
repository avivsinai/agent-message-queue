package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func TestRulesRenderRealPermissions(t *testing.T) {
	// Observed defect agent-message-queue-ltez: the template writes the "+" of a numeric zone name as &#43;.
	old := time.Local
	time.Local = time.FixedZone("+14", 14*60*60)
	t.Cleanup(func() { time.Local = old })
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(),
		ToolPermissions: &ToolPermissions{Items: []ToolPermission{{ID: "p1", Pattern: "git push", Project: "alpha", Risk: "high", Answer: ToolPermissionRuleWritten, LastSeen: now,
			Forget: &Action{Label: "Forget permission", Command: "amq permissions forget p1"}}}, Counts: map[ToolPermissionAnswer]int{ToolPermissionAll: 1, ToolPermissionRuleWritten: 1}},
	}
	var out strings.Builder
	if err := writeLiveHTML(&out, m, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for _, want := range []string{
		"Tool permissions", "git push", "Rule written",
		`data-command="amq permissions forget p1" aria-label="Copy the forget command">Copy command</button>`,
		`data-permission-filter="rule"`, `data-permission-filter="blocked"`,
		// Review finding: PR #2767 review found raw Go time in Rules > Tool permissions.
		`datetime="2026-12-19T12:00:00Z">Dec 20, 02:00 &#43;14</time>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Rules page lacks %q", want)
		}
	}
	if strings.Contains(html, ">amq permissions forget p1<") {
		t.Error("Rules shows the forget command instead of only copying it")
	}
}

// rules.js filters every Rules card by the search text, the Active and All
// chips, and the permission chips. The fake cards hold their words by
// selector, so a search that reads a button label fails here.
func TestRulesScriptFiltersCards(t *testing.T) {
	block := scriptFileBlock(t, "rules.js", "  var stateFilter = \"active\"", "\n  // The standing-rule forms are hidden")
	harness := `
const vm = require("vm");
const assert = require("assert");
function chip(attr, value) { return {attrs:{[attr]:value}, getAttribute(k){ return this.attrs[k]; }, setAttribute(k, v){ this.attrs[k] = v; }}; }
// card(parts, opts): parts maps a selector to its words; a card answers only
// the selectors the script asks for.
function card(parts, opts) {
  opts = opts || {};
  return {hidden:false, dataset: opts.kind ? {permissionKind: opts.kind} : {},
    classList:{contains(name){ return name === "closed" && !!opts.closed; }},
    querySelectorAll(selector){ return selector.split(",").map(s => s.trim()).filter(s => parts[s] !== undefined).map(s => ({textContent: parts[s]})); }};
}
function group(cards, nodes) {
  nodes = nodes || {};
  return {hidden:false, querySelectorAll(selector){ if (selector !== "[data-rules-card]") throw new Error("group asked for " + selector); return cards; }, querySelector(selector){ return nodes[selector] || null; }};
}
function rulesView(groups, query) {
  const search = {value: query || ""}, none = {hidden:true};
  const stateChips = [chip("data-rules-filter", "active"), chip("data-rules-filter", "all")];
  const permissionChips = ["all", "rule", "blocked"].map(kind => chip("data-permission-filter", kind));
  return {dataset:{view:"rules"}, search, none, stateChips, permissionChips,
    querySelector(selector){ return {".view-search": search, "[data-rules-empty]": none}[selector] || null; },
    querySelectorAll(selector){
      if (selector === "[data-rules-group]") return groups;
      if (selector === "[data-rules-filter]") return stateChips;
      if (selector === "[data-permission-filter]") return permissionChips;
      throw new Error("view asked for " + selector);
    }};
}
const context = {document:{addEventListener(){}}};
vm.createContext(context); vm.runInContext(SOURCE, context);
function page(query) {
  const rule = card({".order-text": "Run the full test suite before you push.", ".meta": "All seats in this project", "button": "Remove rule"});
  const other = card({".order-text": "Use the safe branch.", "button": "Remove rule"});
  const open = card({".rules-title": "Ship the refund check."});
  const settled = card({".rules-title": "Accepted subset."}, {closed:true});
  const push = card({".order-text": "git push", ".rules-tags": "Rule written"}, {kind:"rule"});
  const remove = card({".order-text": "rm -rf build", ".rules-tags": "Blocked"}, {kind:"blocked"});
  const bar = {hidden:true}, empty = {hidden:true};
  const standing = group([rule, other]), instructions = group([open, settled]);
  const permissions = group([push, remove], {"[data-permission-filters]": bar, "[data-permission-empty]": empty});
  return {view: rulesView([standing, instructions, permissions], query), rule, other, open, settled, push, remove, bar, empty, standing, instructions, permissions};
}

// Active, the first view: a settled instruction is hidden, the rest show.
let p = page("");
context.filterRules(p.view);
assert.deepStrictEqual([p.rule, p.other, p.open, p.settled, p.push, p.remove].map(c => c.hidden), [false, false, false, true, false, false]);
assert.strictEqual(p.view.stateChips[0].attrs["aria-pressed"], "true", "Active is not pressed");
assert.ok(!p.bar.hidden && p.empty.hidden && p.view.none.hidden, "the permission chips or an empty line are wrong");
// All shows the settled instruction.
context.stateFilter = "all";
context.filterRules(p.view);
assert.strictEqual(p.settled.hidden, false, "All hides a settled instruction");
assert.strictEqual(p.view.stateChips[1].attrs["aria-pressed"], "true", "All is not pressed");
// An unknown chip value falls back to Active.
context.stateFilter = "gone";
context.filterRules(p.view);
assert.strictEqual(context.stateFilter, "active");
assert.strictEqual(p.settled.hidden, true);
// Active hides a group whose cards are all settled; an empty group keeps
// its own empty line.
const settledOnly = group([card({".rules-title": "Old."}, {closed:true})]), noRules = group([]);
const quiet = rulesView([noRules, settledOnly], "");
context.filterRules(quiet);
assert.ok(!noRules.hidden && settledOnly.hidden && quiet.none.hidden, "Active shows a settled-only group or hides an empty one");

// A search reads card words, not buttons, and hides the groups with no match.
p = page("PUSH");
context.filterRules(p.view);
assert.deepStrictEqual([p.rule, p.other, p.push, p.remove].map(c => c.hidden), [false, true, false, true]);
assert.ok(!p.standing.hidden && p.instructions.hidden && !p.permissions.hidden, "search left the wrong groups");
p = page("remove");
context.filterRules(p.view);
assert.ok(p.standing.hidden && p.instructions.hidden && p.permissions.hidden, "a search matched a button label");
assert.strictEqual(p.view.none.hidden, false, "a search that matches nothing does not say so");

// The permission chips narrow only the permission cards; their group stays
// with its chips and says when nothing matches.
p = page("git");
context.permissionFilter = "blocked";
context.filterRules(p.view);
assert.ok(p.push.hidden && p.remove.hidden && !p.permissions.hidden && !p.bar.hidden && !p.empty.hidden, "a permission chip that matches nothing does not say so");
assert.strictEqual(p.view.permissionChips[2].attrs["aria-pressed"], "true", "the chosen permission chip is not pressed");
context.permissionFilter = "all";

// With no decided tool permission, Rules shows the explainer and its one
// line, not "No tool permissions match." or a row of zero filters.
const noneBar = {hidden:true}, noneEmpty = {hidden:true};
context.filterRules(rulesView([group([], {"[data-permission-filters]": noneBar, "[data-permission-empty]": noneEmpty})], ""));
assert.ok(noneBar.hidden && noneEmpty.hidden, "Rules with no permissions shows the filter bar or the no-match note");
`
	runPageScript(t, harness, block)
}

// page.js hands the Rules view to rules.js, as it hands the Inbox to
// inbox.js. Without it the Rules search box filters nothing.
func TestPageScriptHandsRulesFilterToRulesScript(t *testing.T) {
	block := scriptFileBlock(t, "page.js", "  function filter(view) {", "\n  }\n") + "\n  }\n"
	harness := `
const vm = require("vm");
const filtered = [];
const context = {window:{amqRules:{filter(view){ filtered.push(view.dataset.view); }}}};
vm.createContext(context); vm.runInContext(SOURCE, context);
context.filter({dataset:{view:"rules"}});
if (filtered.join() !== "rules") throw new Error("page.js did not hand Rules to rules.js: " + filtered.join());
`
	runPageScript(t, harness, block)
}

// rules.js once caught every form in the Rules view, so the
// one-time instruction forms (Accept, Done, Drop, Again) posted as standing
// rules. It submits only the 3 standing-rule forms; page.js owns the rest.
func TestRuleScriptSubmitsOnlyStandingRuleForms(t *testing.T) {
	block := scriptFileBlock(t, "rules.js", "  document.addEventListener(\"submit\"", "\n  window.amqRules")
	harness := `
const vm = require("vm");
// A form matches the script's own selector: "#rules form" plus an optional
// :is() list of attributes, at least one of which the form must carry.
function form(attr) { return {attr, matches(sel){ const m = /^#rules form(?::is\((.*)\))?$/.exec(sel); if (!m) throw new Error("unexpected selector " + sel); return !m[1] || m[1].split(",").some(a => a.trim().slice(1, -1) === attr); }}; }
let handler = null; const sent = [];
const context = {document:{addEventListener(type, fn){ if (type === "submit") handler = fn; }}, submitRule(f){ sent.push(f.attr); }};
vm.createContext(context); vm.runInContext(SOURCE, context);
for (const attr of ["data-add-order", "data-change-order", "data-withdraw-order", "data-dispatch-form"]) {
  let prevented = false;
  handler({target: form(attr), preventDefault(){ prevented = true; }});
  if (prevented !== (attr !== "data-dispatch-form")) throw new Error(attr + " form: prevented=" + prevented);
}
if (sent.join() !== "data-add-order,data-change-order,data-withdraw-order") throw new Error("rules.js submitted " + sent.join());
`
	runPageScript(t, harness, block)
}

// Standing-rule changes use the page's freshness check. An out-of-date page
// refuses, posts nothing and says to reload. Only a box that holds words is
// told to copy them first: a reload clears them. An up-to-date page posts the
// rule once. The served page shares its real check as window.amqPage.fresh.
func TestRuleScriptStaleRefusalAsksToCopyOnlyTypedWords(t *testing.T) {
	block := freshScript(t) + scriptFileBlock(t, "rules.js", "  async function submitRule(form) {", "\n  document.addEventListener(\"click\"")
	harness := `
const vm = require("vm");
const day = 24 * 60 * 60 * 1000, posts = [];
const context = {confirmedAt: 0, freshnessWindow: 60, Date: {now(){ return day; }},
  async fetch(url, init){ posts.push({url, init}); return {ok: true, status: 200, json: async () => ({id: "order-1"})}; }};
context.window = {amqPage: {fresh(){ return context.fresh(); }}};
vm.createContext(context); vm.runInContext(SOURCE, context);
const reload = "Reload the page before changing standing orders.", copy = " Copy your words first: a reload clears them.";
function form(elements, attr) {
  const status = {textContent:""};
  return {status, elements, dataset:{}, reset(){}, hasAttribute(a){ return a === attr; }, closest(){ return {dataset:{writeToken:"t"}}; },
    querySelector(s){ return s === "button" ? {disabled:false} : s === '[role="status"]' ? status : null; }};
}
(async function(){
  for (const [name, elements, want] of [["empty box", {text:{value:""}}, reload], ["blank box", {text:{value:"  \n"}}, reload], ["box with words", {text:{value:"Run the tests first."}}, reload + copy], ["no box", {}, reload]]) {
    const f = form(elements, "");
    await context.submitRule(f);
    if (f.status.textContent !== want || posts.length) throw new Error(name + " says " + JSON.stringify(f.status.textContent) + " after " + posts.length + " posts");
  }
  context.confirmedAt = day;
  const add = form({text:{value:"Run the tests first."}, audience_kind:{value:""}, audience_name:{value:""}}, "data-add-order");
  await context.submitRule(add);
  if (posts.length !== 1 || JSON.parse(posts[0].init.body).action !== "add-order" || add.status.textContent !== "Rule added.") throw new Error("an up-to-date rule posted " + posts.length + " times and says " + JSON.stringify(add.status.textContent));
})().catch(function(err){ console.error(err); process.exit(1); });
`
	runPageScript(t, harness, block)
	// The rules script reads the page's check through window.amqPage.
	runServedPage(t, newServedInbox(t).page(t), `
  assert.strictEqual(typeof window.amqPage.fresh, "function", "page.js does not share its freshness check");
  assert.strictEqual(window.amqPage.fresh(), true, "a just-confirmed page is not fresh");
`)
}

// Health owns the status pattern. The Sources table keeps the reference
// look at every width: a row heading sits at the top of its row in ink with
// the row line across the full row (the shared page.css rule, Usage uses it
// too), and on a phone the table stays a table with the state on the right.
// Regression: the shared th rule made the source name grey, centered and
// without a row line, and a phone rule stacked each row into labeled blocks.
func TestHealthMarkupMatchesItsRules(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Build(Input{Config: DefaultConfig(), Now: now})
	m.Sources = []SourceView{{Name: "beads", Status: StatusOK, ObservedAt: now}}
	m.RemovableWorktrees = []RemovableWorktree{{Path: "merged-wt", Label: "merged-wt"}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for _, hook := range []string{`<table class="status-table health-sources">`, `<tbody><tr><th scope="row" class="status-team"><span class="health-source-name">Beads</span></th><td>`,
		// Review finding: a worktree with no recorded author lost its "seat unknown".
		`<span class="worktree-name">merged-wt</span><span class="status-machine-detail">seat unknown</span>`} {
		if !strings.Contains(html, hook) {
			t.Errorf("page lacks the markup its rules target: %s", hook)
		}
	}
	flat := func(css string) string { return strings.Join(strings.Fields(css), "") }
	shared := flat(assetText(t, "page.css"))
	if rule := flat(`.status-table tbody th { padding: 8px 8px 8px 0; border-top: 1px solid var(--row-line); color: var(--ink); font-weight: 500; white-space: normal; overflow-wrap: anywhere; vertical-align: top; }`); !strings.Contains(shared, rule) {
		t.Errorf("page.css lacks the shared row heading rule %s", rule)
	}
	health := flat(assetText(t, "health.css"))
	for rest := health; ; {
		at := strings.Index(rest, "@media")
		if at < 0 {
			break
		}
		rest = rest[at+len("@media"):]
		query, _, _ := strings.Cut(rest, "{")
		if block := cssMediaBlocks(health, query); strings.Contains(block, "health-sources") || strings.Contains(block, "status-table") || strings.Contains(block, "status-machine") {
			t.Errorf("health.css @media%s changes the Sources table or the state column: %s", query, block)
		}
	}
}

// On a phone the snapshot facts stack in one column, and each fact name has
// 8 px above it, apart from the fact before it, whatever the root font size.
func TestHealthFactsKeepEightPixelsBetweenFactsOnAPhone(t *testing.T) {
	if got := cssCascadeValue(pageCSS, "(max-width: 520px)", ".health-facts dd + dt", "margin-top"); got != "8px" {
		t.Errorf("a stacked snapshot fact name has %q above it, want 8px", got)
	}
}

// A check problem names its remedy command in the terminal text. Health
// shows the problem's words and copies the command that check.go set,
// never showing it.
func TestHealthProblemCopiesItsRemedyCommand(t *testing.T) {
	now := time.Date(2026, 12, 11, 6, 40, 0, 0, time.UTC)
	dead := func(handle string) Station {
		return Station{Session: "s1", Handle: handle, State: StationOff, Counted: true, Now: []string{"one"},
			StartedAt: now.Add(-4 * time.Hour), EvidenceAt: now.Add(-3 * time.Hour), StateWhy: "no wake; last activity 3 h ago"}
	}
	m := Model{Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now.Add(-time.Minute),
		Stations: []Station{dead("amit2"), dead("amit3")},
		Columns:  []ColumnView{{ID: "doing", Cards: []Card{{ID: "one", Title: "First card", Stage: StageInProgress}}}}}
	problems, _, _ := strings.Cut(viewHTML(t, renderClarityPage(t, m), `<ul class="health-problems status-problems"`), "</ul>")
	// The shared wake check names <handle>, so the page says it in words and
	// copies nothing.
	for _, want := range []string{
		"s1: 2 seats lost their wakes together (amit2, amit3) and show no recent activity; the fleet cannot act until wakes are restored.</",
		`<span class="status-row-meta health-copy">The coordinator checks the wake of each seat.</span>`,
	} {
		if !strings.Contains(problems, want) {
			t.Errorf("Health problem lacks %s:\n%s", want, problems)
		}
	}
	if strings.Contains(problems, "`") || strings.Contains(problems, "agent_safe") || strings.Contains(problems, "data-command") {
		t.Errorf("Health shows or copies the remedy command:\n%s", problems)
	}
	// One dead seat has a whole command, and the page copies it.
	m.Stations = []Station{dead("amit2")}
	problems, _, _ = strings.Cut(viewHTML(t, renderClarityPage(t, m), `<ul class="health-problems status-problems"`), "</ul>")
	if !strings.Contains(problems, `data-command="amq --session s1 wake check --me amit2 --json">Copy command</button>`) {
		t.Errorf("Health does not copy the one seat's wake check:\n%s", problems)
	}
}

// A withdrawal fix with --reason '<reason>', run as copied, would write a
// real withdrawal whose reason is the placeholder. Such a fix gets a plain sentence and no Copy button. A
// dead wake on the same silent seat still copies its whole wake check, and
// the page keeps the withdrawal sentence the terminal also gives.
func TestHealthCopiesNoFixWithAPlaceholder(t *testing.T) {
	now := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	root := "/work/.agent-mail/s1"
	ask := requestMessage("orphan", "todo", "p2p/alpha__beta", "alpha", []string{"beta"}, "s1", now.Add(-24*time.Hour))
	ask.Root = root
	ask.Copies = []MessageCopy{{Root: root, Session: "s1", Agents: []string{"alpha", "beta"}}}
	health := func(presence string) string {
		snap := Snapshot{
			Schema: SnapshotSchema, Generation: 1, PublishedAt: now, labelKey: testLabelKey,
			Messages: map[string]Message{ask.Key: ask},
			Tasks:    map[string]Task{}, Dismissed: map[string]bool{}, ActionCancelled: map[string]bool{}, Withdrawals: map[string]string{}, Facts: map[string]AliasFact{},
			Input: Input{Config: DefaultConfig(), Now: now, Results: []NamedResult{{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}}, {Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: root}}}, Roster: []RosterEntry{{Session: "s1", Handle: "beta", ValidHandle: true, Counted: true, PresenceSource: presence, LastReadAt: now.Add(-2 * time.Hour)}}}}}},
		}
		problems, _, _ := strings.Cut(viewHTML(t, renderClarityPage(t, snap.Project(DefaultConfig(), now, "test")), `<ul class="health-problems status-problems"`), "</ul>")
		return problems
	}
	withdraw := `<span class="status-row-meta health-copy">` + withdrawWords + `</span>`
	live := health("notifier_live")
	if !strings.Contains(live, "Silent agent") || !strings.Contains(live, withdraw) || strings.Contains(live, "data-command") {
		t.Errorf("the withdrawal is copied with its placeholder, or its sentence is missing:\n%s", live)
	}
	dark := health("")
	for _, want := range []string{
		"shows no mail or usage for 2 h. Its wake is dead",
		`data-command="amq --session s1 wake check --me beta --json">Copy command</button>`,
		withdraw,
	} {
		if !strings.Contains(dark, want) {
			t.Errorf("a silent seat with a dead wake lacks %s:\n%s", want, dark)
		}
	}
	if strings.Contains(dark, "&lt;reason&gt;") {
		t.Errorf("a silent seat with a dead wake copies the withdrawal placeholder:\n%s", dark)
	}
	// Two merged pull requests make the accepted one a choice: the finish
	// command names <accepted-PR-number>, so the page says it in words.
	bead := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-task"}, State: StateActive, Structural: true,
		Evidence: []Evidence{{Field: "status", Value: "in_progress"}}}
	merged := Item{Ref: Ref{Kind: RefForge, ID: "github.com/demo/project#12"}, State: StateDone,
		Relations: []Relation{{Kind: RelationSameWork, To: bead.Ref, Basis: "pr_trailer"}},
		Reason:    Reason{Field: "mergedAt", Since: now.Add(-20 * time.Minute)},
		Evidence:  []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "default_base_merge", Value: "true"}}}
	repair := merged
	repair.Ref.ID = "github.com/demo/project#15"
	repair.Reason.Since = now.Add(-15 * time.Minute)
	forge := Snapshot{Generation: 1, PublishedAt: now, labelKey: testLabelKey,
		Tasks: map[string]Task{"task": {ID: "task", Title: "Repair", Authority: "beads", Fact: bead}},
		Input: Input{Results: []NamedResult{
			{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}},
			{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{merged, repair}}},
		}}}
	finish, _, _ := strings.Cut(viewHTML(t, renderClarityPage(t, forge.Project(DefaultConfig(), now, "test")), `<ul class="health-problems status-problems"`), "</ul>")
	if !strings.Contains(finish, "problem-merged_pr_open_bead") || !strings.Contains(finish, "The coordinator finishes it with the pull request that was accepted.") || strings.Contains(finish, "data-command") {
		t.Errorf("the finish command is copied with its placeholder, or its sentence is missing:\n%s", finish)
	}
}

// When the board cannot tell which queues to read, Rules says the tool
// permission read error without an empty project name.
func TestRulesToolPermissionErrorReadsWithoutAProject(t *testing.T) {
	m := Model{Config: DefaultConfig(), GeneratedAt: requestNow}
	AttachToolPermissions(&m)
	if len(m.ToolPermissions.Errors) != 1 || m.ToolPermissions.Errors[0].Code != "membership_unavailable" {
		t.Fatalf("tool permission errors = %+v, want membership_unavailable", m.ToolPermissions.Errors)
	}
	m.ToolPermissions.Errors = append(m.ToolPermissions.Errors, ToolPermissionError{Project: "alpha", Code: "read_failed"})
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	rules := viewHTML(t, withoutEmbeddedAssets(out.String()), `<section class="view" id="rules"`)
	for _, want := range []string{
		`<p class="read-error">Tool permissions could not be read.</p>`,
		`<p class="read-error">Tool permissions for alpha could not be read.</p>`,
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("Rules lacks %s:\n%s", want, rules)
		}
	}
}

// Rules is the reference standing orders page: a header, one search box, one chip row,
// then one row for each rule; New standing rule is a button that opens its
// form, and a settled instruction counts only in All.
func TestRulesPageHasSearchChipsAndCards(t *testing.T) {
	m, stamp := rulesFixture(t)
	m.Orders = []StandingOrder{{Key: "base#o1", ID: "o1", Sender: "user", Created: stamp(time.Hour), Body: "Run the full test suite before you push.", Audience: "All seats in this project"}}
	m.Instructions = []OwnerInstruction{
		{ID: "open-1", Type: "instruction", State: "open", Created: stamp(time.Hour), PromotionID: "promote-1", CurrentID: "promote-1", PromotedAt: stamp(time.Hour), Assignee: "worker-a", Words: "Ship the refund check."},
		{ID: "accepted-1", Type: "instruction", State: "deviated", Created: stamp(time.Hour), CurrentID: "accept-1", AcceptedID: "accept-1", Words: "Accepted subset."},
	}
	var out strings.Builder
	if err := writeLiveHTML(&out, m, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	rules := viewHTML(t, withoutEmbeddedAssets(out.String()), `<section class="view" id="rules"`)
	at := 0
	for _, want := range []string{
		`<header><h1 id="heading-rules">Rules</h1><p class="subline">`,
		`<input type="search" class="search view-search" id="rules-search" placeholder="Search rules" autocomplete="off" spellcheck="false" data-view-state>`,
		`<button type="button" class="chip" data-rules-filter="active" aria-pressed="true">Active 3</button><button type="button" class="chip" data-rules-filter="all" aria-pressed="false">All 4</button>`,
		`<h2 class="list-heading" id="rules-standing-heading">Standing rules · 1</h2>`,
		// Review of the Rules page: a fold with no id closed at each new
		// snapshot. page.js keeps the state of an .item-details with an id.
		`<details class="note rules-explain item-details" id="rules-standing-about"><summary>What a standing rule is</summary>`,
		`<details class="rules-new"><summary class="btn">New standing rule</summary><form class="card rules-add" data-add-order hidden>`,
		`<div class="list rules-list"><article class="row" data-rules-card>`,
		`<p class="order-text order-body">Run the full test suite before you push.</p>`,
		// The page says agents where the record says seats.
		`<span>All agents in this project</span><span>From you · added <time datetime="2026-12-19T11:00:00Z">Dec 19, 11:00 UTC</time></span>`,
		`<span class="order-status active">active</span>`,
		`data-change-order="base#o1"`, `data-withdraw-order="base#o1"`,
		`<details class="note rules-explain item-details" id="rules-instructions-about"><summary>What a one-time instruction is</summary>`,
		`<article class="row" data-rules-card id="instruction-open-1">`,
		`<details class="rules-words item-details" id="instruction-open-1-words"><summary>Your exact words</summary>`,
		`<article class="row closed" data-rules-card id="instruction-accepted-1">`,
		`<details class="note rules-explain item-details" id="rules-permissions-about"><summary>How tool permissions work</summary>`,
		`<article class="row" data-rules-card data-permission-kind="rule">`,
	} {
		i := strings.Index(rules[at:], want)
		if i < 0 {
			t.Fatalf("Rules lacks, or misorders, %q:\n%s", want, rules)
		}
		at += i + len(want)
	}
	firstCard := strings.Index(rules, "data-rules-card")
	if n := strings.Count(rules[:firstCard], `class="search`); n != 1 {
		t.Errorf("Rules has %d search boxes before its first card, want 1", n)
	}
	if n := strings.Count(rules[:firstCard], `class="chips"`); n != 1 {
		t.Errorf("Rules has %d chip rows before its first card, want 1", n)
	}
	if strings.Contains(rules, ">2026-12-19T") {
		t.Error("Rules shows a raw time stamp")
	}
	// A page that cannot write shows no New standing rule button.
	var static strings.Builder
	if err := WriteHTML(&static, m, ""); err != nil {
		t.Fatal(err)
	}
	if page := withoutEmbeddedAssets(static.String()); strings.Contains(page, "rules-new") || strings.Contains(page, "data-add-order") {
		t.Error("a read-only page offers New standing rule")
	}
}

// A project with no rule of any kind shows one left-aligned block that names
// the next steps, not three empty groups under a search box and zero chips.
// A finger gets 44px on the disclosure lines of Rules and Usage.
func TestRulesPageWithNoRulesIsOneEmptyBlock(t *testing.T) {
	m, _ := rulesFixture(t)
	m.ToolPermissions = &ToolPermissions{}
	var out strings.Builder
	if err := writeLiveHTML(&out, m, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	rules := viewHTML(t, withoutEmbeddedAssets(out.String()), `<section class="view" id="rules"`)
	if strings.Count(rules, `class="empty"`) != 1 || !strings.Contains(rules, `<div class="empty" data-owner-instructions><h2>No rules yet</h2><p>`) || !strings.Contains(rules, `<summary class="btn">New standing rule</summary>`) {
		t.Errorf("Rules with no rule is not one empty block with its next step:\n%s", rules)
	}
	for _, extra := range []string{`class="chips"`, `class="search`, "data-rules-card", `id="rules-instructions-heading"`, `id="rules-permissions-heading"`} {
		if strings.Contains(rules, extra) {
			t.Errorf("Rules with no rule shows %q", extra)
		}
	}
	touch := "(pointer: coarse), (max-width: 860px)"
	for file, selectors := range map[string][]string{"rules.css": {".rules-explain > summary", ".rules-words > summary"}, "usage.css": {".usage-disclosure > summary"}} {
		for _, selector := range selectors {
			if got := cssCascadeValue(assetText(t, file), touch, selector, "min-height"); got != "44px" {
				t.Errorf("%s on a touch or narrow screen is %q tall, want 44px", selector, got)
			}
		}
	}
}

// Rules shows no codes: a history error is one plain red line, an overdue
// promise is sentence case with a readable due time, a permission read error
// names no code, and a permission pattern is card text, not a code font.
func TestRulesCardsShowNoCodes(t *testing.T) {
	m, stamp := rulesFixture(t)
	m.Instructions = []OwnerInstruction{
		{ID: "broken-1", Type: "instruction", State: "error", Created: stamp(time.Hour), PromotionID: "promote-b", ErrorCode: "unsupported_proof", Words: "Broken history."},
		{ID: "promise-1", Type: "instruction", State: "open", Created: stamp(time.Hour), PromotionID: "promote-p", CurrentID: "promote-p", PromotedAt: stamp(time.Hour), Assignee: "worker-a", Words: "Keep the promise.",
			Promises: []instruction.Promise{{Number: 2, Text: "Ship it", State: instruction.PromiseStateOpen, Due: stamp(time.Minute),
				History: []instruction.PromiseRedate{{PreviousDue: stamp(2 * time.Hour), Reason: "CI was down", RedatedAt: stamp(90 * time.Minute), EscalationID: "esc-7f3a"}}}}},
		{ID: "accepted-2", Type: "instruction", State: "deviated", Created: stamp(time.Hour), CurrentID: "accept-9c1e", AcceptedID: "accept-9c1e", Words: "Another way."},
		// An import whose proof failed has no words, and its title is plain
		// words, not the raw message id. The source keeps the type
		// and the error code, as source/amq.go maps it.
		{ID: "import-5d8e", Type: "owner_import", Created: stamp(time.Hour), ErrorCode: "invalid_proof"},
	}
	m.ToolPermissions.Errors = []ToolPermissionError{{Project: "beta", Code: "parse_failed"}}
	rules := rulesSection(t, m)
	for _, want := range []string{
		`<p class="read-error">The history of this instruction could not be read, so it cannot be changed here.</p>`,
		`<p>Promise #2 · <span class="rules-overdue">Overdue</span> · due Dec 19, 11:59 UTC · open: Ship it</p>`,
		`<p class="read-error">Tool permissions for beta could not be read.</p>`,
		`<p class="order-text">git push</p>`,
		// A group with no row says so in one line.
		`<p class="note rules-line">No standing rules.</p>`,
		// The overdue clock, the accepted change and the re-date show no stored
		// keys or record ids.
		`<p class="note rules-line">No progress yet. It is overdue 24 h after it was given.</p>`,
		`<span>One-time instruction · done another way, accepted · `,
		`<p class="note rules-line">You accepted the other way.</p>`,
		`<p>Moved from Dec 19, 10:00 UTC on Dec 19, 10:30 UTC: CI was down</p>`,
		`<h3 class="rules-title">The words of this instruction could not be read</h3>`,
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("Rules lacks %q", want)
		}
	}
	for _, code := range []string{"unsupported_proof", "History error", "PROMISE", "parse_failed", "rules-pattern", " 2026-12-19T", ">2026-12-19T",
		"esc-7f3a", ">accept-9c1e", "accept-9c1e<", ">import-5d8e", "import-5d8e<", "invalid_proof", "Overdue clock", "promotion time", "Deviation accepted", "deviated", "standing_order"} {
		if strings.Contains(rules, code) {
			t.Errorf("Rules shows %q", code)
		}
	}
	if strings.Contains(assetText(t, "rules.css"), "monospace") {
		t.Error("rules.css sets a code font")
	}
}

// rulesFixture pins the clock zone to UTC and returns a read Rules model at
// noon on 19 Dec 2026 with one rule-written permission, and stamp, which
// writes a time d before noon. A test adds its own rules and instructions.
func rulesFixture(t *testing.T) (Model, func(d time.Duration) string) {
	t.Helper()
	old := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = old })
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), InstructionsRead: true, UnrecordedRead: true,
		ToolPermissions: &ToolPermissions{Items: []ToolPermission{{ID: "p1", Pattern: "git push", Project: "alpha", Risk: "high", Answer: ToolPermissionRuleWritten, LastSeen: now}},
			Counts: map[ToolPermissionAnswer]int{ToolPermissionAll: 1, ToolPermissionRuleWritten: 1}}}
	return m, func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
}
