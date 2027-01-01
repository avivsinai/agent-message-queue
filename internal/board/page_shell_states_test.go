package board

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// cssRuleDeclarations returns the declarations of every top-level rule (one
// outside @media) whose selector list holds selector, later rules last, as
// property -> value. Whitespace is dropped so a test can compare values.
func cssRuleDeclarations(css, selector string) map[string]string {
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
	flat := func(s string) string { return strings.Join(strings.Fields(s), "") }
	out := map[string]string{}
	depth, start := 0, 0
	head := ""
	for i, r := range css {
		switch r {
		case '{':
			if depth == 0 {
				head = css[start:i]
			}
			depth++
			start = i + 1
		case '}':
			// Joined media blocks keep their own closing brace; a stray one
			// ends nothing.
			depth = max(depth-1, 0)
			if depth == 0 {
				for _, one := range strings.Split(head, ",") {
					if flat(one) == flat(selector) {
						for _, declaration := range strings.Split(css[start:i], ";") {
							if name, value, ok := strings.Cut(declaration, ":"); ok {
								out[flat(name)] = flat(value)
							}
						}
					}
				}
			}
			start = i + 1
		}
	}
	return out
}

// On an out-of-date board the Inbox options are disabled, and the shared faded
// look of a disabled button once took the ink from their words. An option
// carries the question's words, so it never fades: its row is a label, which
// the button rule does not reach, and the rule of a disabled row changes its
// border only.
func TestDisabledOptionRowKeepsFullInk(t *testing.T) {
	if got := cssRuleDeclarations(pageCSS, "button:disabled"); got["opacity"] != ".55" {
		t.Fatalf("the shared disabled button rule changed: %v", got)
	}
	got := cssRuleDeclarations(pageCSS, ".option:has(input:disabled:not(:checked))")
	if len(got) != 1 || got["border-color"] != "var(--line)" {
		t.Errorf("a disabled option row changes more than its border: %v", got)
	}
}

// Every CSS variable a page rule reads is set in the stylesheet. An unset name
// makes the whole declaration invalid, so a misspelt font variable silently
// drops the monospace look of the review text.
func TestEveryCSSVariableReadIsSet(t *testing.T) {
	css := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(pageCSS, "")
	set := map[string]bool{}
	for _, m := range regexp.MustCompile(`(--[\w-]+)\s*:`).FindAllStringSubmatch(css, -1) {
		set[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`var\(\s*(--[\w-]+)`).FindAllStringSubmatch(css, -1) {
		if !set[m[1]] {
			t.Errorf("the stylesheet reads %s, which no rule sets", m[1])
		}
	}
}

// The stale notice is one flex row: the words grow, the button wraps to its own line
// when the column is narrow.
func TestStaleNoticeLaysOutWordsThenButton(t *testing.T) {
	notice := cssRuleDeclarations(pageCSS, ".snapshot-stale")
	if notice["display"] != "flex" || notice["flex-wrap"] != "wrap" || notice["align-items"] != "center" {
		t.Errorf("the stale notice is not a wrapping flex row: %v", notice)
	}
	if words := cssRuleDeclarations(pageCSS, ".snapshot-stale > [data-stale-text]"); words["flex"] == "" {
		t.Error("the stale notice words do not take the row's free width")
	}
	var out strings.Builder
	if err := WriteHTML(&out, Model{Stale: true}, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	at := strings.Index(html, `<p class="snapshot-stale`)
	if at < 0 {
		t.Fatal("no stale notice")
	}
	rendered := html[at : at+strings.Index(html[at:], "</p>")]
	// The sync copy has the project-folder hint, since sync reads the folder
	// it runs in.
	words, button := strings.Index(rendered, "<span data-stale-text>"), strings.Index(rendered, `<button type="button" class="btn copy" data-command="amq-board sync" data-project-folder>Copy command</button>`)
	if words < 0 || button < 0 || words > button {
		t.Errorf("the stale notice is not its words then a Copy command button that says to run it from the project folder: %s", rendered)
	}
}

// At 390-860px a short page has no empty band between the stacked menu and
// the title. The shell keeps the reference rule and the narrow
// layout packs its rows at the top.
func TestStackedMenuStartsThePageBelowIt(t *testing.T) {
	flat := func(css string) string { return strings.Join(strings.Fields(css), "") }
	if !strings.Contains(flat(pageCSS), flat(".shell { display: flex; flex-wrap: wrap; min-height: 100vh; }")) {
		t.Fatal("the shell lost its reference rule")
	}
	narrow := cssMediaBlocks(flat(pageCSS), "(max-width:860px)")
	if !strings.Contains(narrow, flat(".shell { align-content: flex-start; }")) {
		t.Error("the stacked menu and the page stretch apart on a short page")
	}
}

// A long button label such as "Ask to remove <handle>" wraps inside the
// button instead of running past its card, and a finger gets a 44 px target
// on the menu items and the buttons on a touch screen or a narrow window.
func TestButtonsWrapAndTouchTargetsAreTall(t *testing.T) {
	button := cssRuleDeclarations(pageCSS, ".btn")
	for name, want := range map[string]string{"max-width": "100%", "white-space": "normal", "overflow-wrap": "anywhere"} {
		if button[name] != want {
			t.Errorf(".btn %s = %q, want %q", name, button[name], want)
		}
	}
	// The touch rule must also come after the base rule for the same
	// selector: an earlier one loses to the base size.
	touch := "(pointer: coarse), (max-width: 860px)"
	for _, selector := range []string{".btn", ".chip", ".nav-item", ".btn.team-mini", ".btn.tool-btn", ".close-btn", "a.ask-link", ".team-q-state a"} {
		if got := cssCascadeValue(pageCSS, touch, selector, "min-height"); got != "44px" {
			t.Errorf("%s on a touch or narrow screen is %q tall, want 44px", selector, got)
		}
	}
	for _, selector := range []string{".btn.tool-btn", ".close-btn"} {
		if got := cssCascadeValue(pageCSS, touch, selector, "min-width"); got != "44px" {
			t.Errorf("%s on a touch or narrow screen is %q wide, want 44px", selector, got)
		}
	}
}

// cssCascadeValue returns the value the last rule for selector sets for name,
// in file order, reading the top-level rules and the rules inside @media
// blocks whose query is query: what the browser applies to that selector
// when the query matches.
func cssCascadeValue(css, query, selector, name string) string {
	flat := func(s string) string { return strings.Join(strings.Fields(s), "") }
	css = flat(regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, ""))
	media := "@media" + flat(query)
	value, start := "", 0
	var heads []string
	for i, r := range css {
		switch r {
		case '{':
			heads = append(heads, css[start:i])
			start = i + 1
		case '}':
			if len(heads) == 0 {
				start = i + 1
				continue
			}
			head := heads[len(heads)-1]
			heads = heads[:len(heads)-1]
			applies := len(heads) == 0 || (len(heads) == 1 && heads[0] == media)
			if applies && !strings.HasPrefix(head, "@") && slices.Contains(strings.Split(head, ","), flat(selector)) {
				for _, declaration := range strings.Split(css[start:i], ";") {
					if key, v, ok := strings.Cut(declaration, ":"); ok && key == name {
						value = v
					}
				}
			}
			start = i + 1
		}
	}
	return value
}

// Review finding (#3187): a page with no script never updates, but it was
// served with a green light beside the word Live, also when it was out of date.
func TestServedPageHidesLiveLightUntilScriptRuns(t *testing.T) {
	var out bytes.Buffer
	if err := WriteLiveHTML(&out, Model{}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"live", "bar-live"} {
		if !strings.Contains(out.String(), `id="`+id+`" hidden>`) {
			t.Errorf("the served page shows #%s before the script runs", id)
		}
	}
}

// The footer and the bar of a narrow screen agree with the stale notice at
// the top: an out-of-date board never reads as live, and the light is green
// only beside the word Live.
func TestFooterAgreesWithStaleNotice(t *testing.T) {
	block := pageScriptBlock(t, "  var liveNode = document.getElementById(\"live\");", "  function stateText(value)")
	harness := `
const vm = require("vm"), assert = require("assert");
function node() {
  const names = new Set();
  return {hidden: false, textContent: "", classList: {toggle(name, on) { if (on) { names.add(name); } else { names.delete(name); } }, contains(name) { return names.has(name); }}};
}
const nodes = {"live": node(), "live-text": node(), "live-fail": node(), "live-fail-text": node(), "live-fail-age": node(), "bar-live": node(), "bar-live-text": node()};
const now = Date.parse("2026-12-23T10:00:00Z");
let current = false;
nodes.live.hidden = nodes["bar-live"].hidden = true; // as served
const context = {
  document: {getElementById(id) { return nodes[id] || null; }},
  Date: {now() { return now; }},
  publishedAt: now - 2 * 3600000, confirmedAt: now - 2 * 3600000,
  ageText(ms) { return Math.floor(ms / 3600000) + "h"; },
  fresh() { return current; },
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
context.syncLiveStatus();
assert.strictEqual(nodes["live-text"].textContent, "Out of date · waiting for new data", "the footer reads as live on an out-of-date board");
assert.ok(nodes.live.classList.contains("is-paused"), "the out-of-date footer keeps the green light");
assert.strictEqual(nodes["bar-live-text"].textContent, "Out of date", "the bar reads as live on an out-of-date board");
assert.ok(nodes["bar-live"].classList.contains("is-paused"), "the out-of-date bar keeps the green light");
assert.ok(!nodes.live.hidden && !nodes["bar-live"].hidden, "the script does not show the light");
assert.ok(nodes["live-fail"].hidden, "an out-of-date board is not a failed update");
// A held update is newer data the page already has: its line stays.
context.liveWaiting = true;
context.syncLiveStatus();
assert.strictEqual(nodes["live-text"].textContent, "Paused · the next update waits while you work");
assert.strictEqual(nodes["bar-live-text"].textContent, "Paused");
context.liveWaiting = false;
current = true;
context.confirmedAt = now - 15000;
context.syncLiveStatus();
assert.strictEqual(nodes["live-text"].textContent, "Live · updated 15 s ago");
assert.ok(!nodes.live.classList.contains("is-paused"), "a current board keeps the paused dot");
assert.strictEqual(nodes["bar-live-text"].textContent, "Live");
assert.ok(!nodes["bar-live"].classList.contains("is-paused") && !nodes["bar-live"].classList.contains("is-failed"), "a current board's bar does not show the green light");
// Review finding: after a press on "Try again" the light stayed green beside
// "Updating snapshot…" while the page was fresh. An update by hand is grey.
context.liveMessage = "Updating snapshot…";
context.syncLiveStatus();
assert.strictEqual(nodes["live-text"].textContent, "Updating snapshot…");
assert.ok(nodes.live.classList.contains("is-paused") && nodes["bar-live"].classList.contains("is-paused"), "an update by hand keeps the green light");
assert.strictEqual(nodes["bar-live-text"].textContent, "Updating");
context.liveMessage = "";
// A failed update: the bar says so in its one word, and its light is not green.
context.liveError = true;
context.syncLiveStatus();
assert.strictEqual(nodes["bar-live-text"].textContent, "Not updating");
assert.ok(nodes["bar-live"].classList.contains("is-failed") && !nodes["bar-live"].classList.contains("is-paused"), "a failed update keeps the bar's green light");
`
	runPageScript(t, harness, block)
}

// Review finding: a page opened with a stopped collector must show the failure without a page replacement.
func TestStoppedCollectorFooterNamesCoordinator(t *testing.T) {
	const reason = "No collector is running, so this board is not updated. Ask the coordinator to restart the board."
	published := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	snapshot, err := json.Marshal(buildPageModel(Model{GeneratedAt: published, PublishedAt: published, Generation: 1, OverlayRevision: "overlay-1", Sources: []SourceView{{Name: "board-collector", Status: StatusDegraded, Detail: reason}}}))
	if err != nil {
		t.Fatal(err)
	}
	block := pageScriptBlock(t, "  var liveNode = document.getElementById(\"live\");", "  document.addEventListener(\"click\", function (event) {\n    if (!event.target.closest(\"[data-retry]\"))")
	harness := strings.Replace(`
const vm = require("vm"), assert = require("assert");
function node() { return {hidden: false, textContent: "", classList: {toggle() {}}}; }
const nodes = {"live": node(), "live-text": node(), "live-fail": node(), "live-fail-text": node(), "live-fail-age": node(), "bar-live": node(), "bar-live-text": node()};
const now = Date.parse("2026-12-23T10:00:00Z");
const reason = "No collector is running, so this board is not updated. Ask the coordinator to restart the board.";
const snapshot = SNAPSHOT;
let applies = 0;
const document = {
  hidden: false, title: "demo", activeElement: null, body: {dataset: {answerHoldMs: "15000"}},
  querySelector() { return null; }, querySelectorAll() { return []; }, addEventListener() {},
  getElementById(id) { return nodes[id] || null; }
};
const context = {
  document,
  window: {setInterval() { return 0; }, setTimeout() { return 1; }, amqInbox: {pending() { return false; }}, getSelection() { return {isCollapsed: true}; }},
  Date: {now() { return now; }}, Promise, JSON, Number, Error,
  publishedAt: now, confirmedAt: now, snapshot,
  ageText() { return "0s"; }, fresh() { return true; },
  liveFailure(kind) { return new Error(kind); }, responseFailure() { return new Error("status"); }, networkFailure() { throw new Error("network"); },
  snapshotVisibleContentChanged() { return false; }, say() {},
  fetch(url) {
    assert.strictEqual(url, "pane.json");
    return Promise.resolve({ok: true, json() { return Promise.resolve({generation: 1, generated_at: "2026-12-23T10:00:00Z", published_at: "2026-12-23T10:00:00Z", confirmed_at: null,
      overlay_revision: "overlay-1", answer_hold_ms: 15000, stale: false, published_age_seconds: 0, sources: [{name: "board-collector", status: "degraded", detail: reason}]}); }});
  },
  freshPage() { return Promise.resolve({model: snapshot, document: {title: "demo"}, views: []}); },
  applyFreshPage() { applies++; }
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
(async function() {
  context.syncLiveStatus();
  assert.strictEqual(nodes["live-fail"].hidden, false);
  assert.strictEqual(nodes["live-fail-text"].textContent, reason);
  assert.strictEqual(nodes["bar-live-text"].textContent, "Not updating");
  await context.check(true);
  assert.strictEqual(applies, 0, "an unchanged stopped collector replaced the page on its first poll");
  assert.strictEqual(nodes["live-fail-text"].textContent, reason);
  context.collectorFailReason = "";
  context.syncLiveStatus();
  assert.strictEqual(nodes["live-fail"].hidden, true);
  assert.strictEqual(nodes["live-text"].textContent, "Live · updated 0 s ago");
})().catch(function(error) { console.error(error.stack); process.exitCode = 1; });
`, "SNAPSHOT", string(snapshot), 1)
	runPageScript(t, harness, block)
}

// A failed update names the kind of failure in plain words: the board is
// not reachable, it refused or no longer serves the page, it had an error, or
// it sent data the page cannot read. The raw error text never reaches the
// footer.
func TestFailedUpdateSaysWhyInPlainWords(t *testing.T) {
	block := pageScriptBlock(t, "  var liveNode = document.getElementById(\"live\");", "  document.addEventListener(\"click\", function (event) {\n    if (!event.target.closest(\"[data-retry]\"))")
	harness := `
const vm = require("vm"), assert = require("assert");
function node() { return {hidden: false, textContent: "", classList: {toggle() {}}}; }
const nodes = {"live": node(), "live-text": node(), "live-fail": node(), "live-fail-text": node(), "live-fail-age": node()};
const now = Date.parse("2026-12-23T10:00:00Z");
const secret = "dial tcp 127.0.0.1:7777: connect: connection refused /home/owner/.agent-mail";
const pane = {generation: 2, generated_at: "2026-12-23T10:00:00Z", published_at: "2026-12-23T10:00:00Z", stale: false, published_age_seconds: 0, sources: []};
let paneReply, pageReply;
function status(code) { return () => Promise.resolve({ok: false, status: code, json() { return Promise.reject(new Error(secret)); }, text() { return Promise.resolve(secret); }}); }
function body(value) { return () => Promise.resolve({ok: true, status: 200, json() { return typeof value === "string" ? Promise.reject(new SyntaxError(secret)) : Promise.resolve(value); }, text() { return Promise.resolve(value); }}); }
const context = {
  document: {getElementById(id) { return nodes[id] || null; }, querySelector() { return null; }, querySelectorAll() { return []; }, body: {dataset: {}}},
  window: {setInterval() { return 0; }, setTimeout() { return 0; }, amqInbox: {pending() { return false; }}},
  Date: {now() { return now; }, parse: Date.parse},
  Error, SyntaxError, Promise, JSON, Number, Object,
  publishedAt: now, confirmedAt: now,
  snapshot: {generation: 1, generated_at: "2026-12-23T09:00:00Z"},
  ageText() { return "1m"; },
  fresh() { return true; },
  say() {},
  pageViews: "section.view",
  DOMParser: function () { this.parseFromString = function () { return {documentElement: {}, querySelector() { return null; }, querySelectorAll() { return []; }, getElementById() { return {textContent: "{not json " + secret}; }}; }; },
  fetch(url) { return url === "pane.json" ? paneReply() : pageReply(); },
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
const offline = () => Promise.reject(new TypeError(secret));
const cases = [
  ["the board is not reachable", offline, body(pane), "The board could not be reached. Check that it is still running."],
  ["the token is refused", status(401), body(pane), "The board refused this page. Reload the page."],
  ["the page is forbidden", status(403), body(pane), "The board refused this page. Reload the page."],
  ["the page is gone", status(404), body(pane), "The board no longer serves this page. Reload the page."],
  ["the page was removed", status(410), body(pane), "The board no longer serves this page. Reload the page."],
  ["the board had an error", status(502), body(pane), "The board service had an error."],
  ["the snapshot is not JSON", body("<html>"), body(pane), "The board sent data this page cannot read. Reload the page."],
  ["the snapshot has no time", body({generation: 2}), body(pane), "The board sent data this page cannot read. Reload the page."],
  ["the page read is not reachable", body(pane), offline, "The board could not be reached. Check that it is still running."],
  ["the page read had an error", body(pane), status(500), "The board service had an error."],
  ["the page model is not JSON", body(pane), body("<html>"), "The board sent data this page cannot read. Reload the page."],
  ["another status", status(418), body(pane), ""],
];
(async function () {
  for (const [name, pane, page, reason] of cases) {
    paneReply = pane; pageReply = page;
    context.stateError(false);
    await context.check(false);
    const text = nodes["live-fail-text"].textContent;
    assert.ok(!nodes["live-fail"].hidden, name + ": the failure line is hidden");
    assert.strictEqual(text, "Could not load new data." + (reason ? " " + reason : ""), name);
    assert.ok(!/dial|refused:|127\\.0|agent-mail|json|html|SyntaxError|TypeError/i.test(text), name + ": raw error text reached the footer: " + text);
  }
  // A recovered update clears the reason with the failure.
  context.stateError(false);
  assert.ok(nodes["live-fail"].hidden, "a recovered update kept the failure line");
})().catch(function (error) { console.error(error); process.exit(1); });
`
	runPageScript(t, harness, block)
}

// A failed update shows the same round dot as the Live line, on the words' first
// line.
func TestFailedUpdateShowsRoundDotInline(t *testing.T) {
	var out strings.Builder
	if err := WriteLiveHTML(&out, Model{GeneratedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	if !strings.Contains(html, `<p class="live-fail" id="live-fail" hidden><span class="live-dot" aria-hidden="true"></span><span><span role="alert" id="live-fail-text"></span> <span class="muted" id="live-fail-age"></span> <button type="button" class="linkish" data-retry>Try again</button></span></p>`) {
		t.Error("the failed update line is not a round dot beside one block of words")
	}
	if got := cssRuleDeclarations(pageCSS, ".live-dot"); got["border-radius"] != "50%" || got["background"] != "var(--good)" {
		t.Errorf("the live dot is not a round green light: %v", got)
	}
	if got := cssRuleDeclarations(pageCSS, ".is-paused > .live-dot"); got["background"] != "transparent" {
		t.Errorf("the light stays green while the page waits or is out of date: %v", got)
	}
	if got := cssRuleDeclarations(pageCSS, ".live-fail .live-dot"); got["background"] != "var(--danger)" {
		t.Errorf("the failed update dot is not in the danger colour: %v", got)
	}
	if got := cssRuleDeclarations(pageCSS, ".live-fail"); got["align-items"] != "baseline" || got["flex-wrap"] != "" {
		t.Errorf("the dot does not stay on the words' first line: %v", got)
	}
	if got := cssRuleDeclarations(pageCSS, ".live-fail::before"); len(got) != 0 {
		t.Errorf("the failed update line still draws its own marker: %v", got)
	}
}

// "Open thread", "What a standing rule is", "Snapshot details" and every
// other disclosure toggle shows the
// same drawn chevron from one shared rule; no page draws its own.
func TestEveryDisclosureShowsTheSharedChevron(t *testing.T) {
	closed := cssRuleDeclarations(pageCSS, "details > summary:not(.btn)::before")
	if closed["content"] != `""` || closed["border-right"] != "1.5pxsolidcurrentColor" || closed["transform"] != "translateY(-1px)rotate(-45deg)" {
		t.Errorf("no shared chevron for every disclosure toggle: %v", closed)
	}
	if open := cssRuleDeclarations(pageCSS, "details[open] > summary:not(.btn)::before"); open["transform"] != "translateY(-3px)rotate(45deg)" {
		t.Errorf("an open disclosure's chevron does not point down: %v", open)
	}
	rules := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(pageCSS, "")
	if drawn := regexp.MustCompile(`summary[^{}]*::(?:before|after)[^{}]*\{[^}]*\bcontent\s*:`).FindAllString(rules, -1); len(drawn) != 1 {
		t.Errorf("summary markers drawn %d times, want the one shared rule: %q", len(drawn), drawn)
	}
	// The toggles the owner named render as plain summaries the rule matches.
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	var out strings.Builder
	if err := WriteHTML(&out, healthFixture(now), ""); err != nil {
		t.Fatal(err)
	}
	for _, toggle := range []string{"<summary>What a standing rule is</summary>", "<summary>Snapshot details</summary>"} {
		if !strings.Contains(out.String(), toggle) {
			t.Errorf("page lacks the plain toggle %s", toggle)
		}
	}
}

// With only the Teams page selected, the page script finds the write token:
// the served Teams-only page posts the owner's message with the token.
func TestTeamsOnlyPageSendsWithTheWriteToken(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "good", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	model := Model{Config: Config{Pages: []string{"team"}}, GeneratedAt: now, PublishedAt: now,
		Roster: []RosterSession{{Session: "good", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "good", Handle: "good-lead", Role: "lead"}}}}}}
	(Snapshot{BaseRoot: root}).fillTeam(&model)
	var page strings.Builder
	if err := writeLiveHTML(&page, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	if markup := withoutEmbeddedAssets(page.String()); strings.Contains(markup, `data-view="inbox"`) || !strings.Contains(markup, `data-owner-send-form data-session="good" data-handle="good-lead"`) {
		t.Fatal("fixture is not a Teams-only page with the lead's message box")
	}
	runServedPage(t, page.String(), `
  const form = document.querySelector('form[data-owner-send-form][data-session="good"]');
  form.querySelector("[data-owner-send-text]").value = "Ship the fix today.";
  fire("submit", form);
  await settle(); await settle();
  const sent = posts.filter(p => p.url === "actions");
  assert.strictEqual(sent.length, 1, "the Teams-only page did not send: " + form.querySelector(".owner-send-result").textContent);
  assert.strictEqual(sent[0].options.headers["X-AMQ-Write-Token"], "fixture-authority", "the send carried no write token");
  const body = JSON.parse(sent[0].options.body);
  assert.deepStrictEqual([body.action, body.session, body.handle, body.text], ["send.handle", "good", "good-lead", "Ship the fix today."]);
`)
}
