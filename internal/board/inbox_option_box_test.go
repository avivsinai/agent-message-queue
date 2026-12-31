package board

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

// optionBoxCard is one Inbox card as the owner sees it before any click: the
// text outside hidden elements and closed disclosures (a closed disclosure
// shows only its summary), the option boxes, the visible copy buttons, and
// whether the card holds a command field.
type optionBoxCard struct {
	visible       string
	boxes         []optionBox
	visibleCopies []string
	commandField  bool
}

// optionBox is one option row. On a page that can answer, the row holds a
// radio input: it names the option, and says if the row starts chosen.
type optionBox struct {
	tag, option       string
	disabled, checked bool
	radio, ownWords   bool
	text              string
}

func readOptionBoxCard(t *testing.T, page, cardID string) optionBoxCard {
	t.Helper()
	source := boardRawTextElements.ReplaceAllString(page, "$1$2")
	decoder := xml.NewDecoder(strings.NewReader(source))
	decoder.Strict = false
	decoder.AutoClose = xml.HTMLAutoClose
	decoder.Entity = xml.HTMLEntity
	type frame struct {
		tag                string
		hides, closed, box bool
	}
	var card optionBoxCard
	var stack []frame
	inCard, found := false, false
	hidden := func() bool {
		for i, f := range stack {
			if f.hides {
				return true
			}
			// A closed disclosure shows its summary child only.
			if f.closed && (i+1 >= len(stack) || stack[i+1].tag != "summary") {
				return true
			}
		}
		return false
	}
	within := func(test func(frame) bool) bool {
		for _, f := range stack {
			if test(f) {
				return true
			}
		}
		return false
	}
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch token := token.(type) {
		case xml.StartElement:
			attrs := map[string]string{}
			for _, attr := range token.Attr {
				attrs[attr.Name.Local] = attr.Value
			}
			if !inCard {
				if token.Name.Local == "article" && attrs["id"] == cardID {
					inCard, found = true, true
					stack = nil
				} else {
					continue
				}
			}
			_, hides := attrs["hidden"]
			_, open := attrs["open"]
			_, readonly := attrs["readonly"]
			classes := " " + attrs["class"] + " "
			f := frame{tag: token.Name.Local, hides: hides, closed: token.Name.Local == "details" && !open, box: strings.Contains(classes, " option ")}
			if f.tag == "textarea" && readonly || strings.Contains(classes, " cmd ") {
				card.commandField = true
			}
			if f.box {
				card.boxes = append(card.boxes, optionBox{tag: f.tag})
			}
			if f.tag == "input" && attrs["type"] == "radio" && len(card.boxes) > 0 && within(func(f frame) bool { return f.box }) {
				box := &card.boxes[len(card.boxes)-1]
				box.radio, box.option = true, attrs["data-option"]
				_, box.disabled = attrs["disabled"]
				_, box.checked = attrs["checked"]
				_, box.ownWords = attrs["data-own-words"]
			}
			stack = append(stack, f)
			if command := attrs["data-command"]; command != "" && !hidden() {
				card.visibleCopies = append(card.visibleCopies, command)
			}
			if value := attrs["value"]; value != "" && attrs["type"] != "hidden" && !hidden() {
				card.visible += " " + value
			}
		case xml.EndElement:
			if !inCard {
				continue
			}
			if len(stack) == 0 {
				inCard = false
				continue
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				inCard = false
			}
		case xml.CharData:
			if !inCard || len(stack) == 0 || hidden() {
				continue
			}
			text := string(token)
			card.visible += text
			if within(func(f frame) bool { return f.box }) {
				card.boxes[len(card.boxes)-1].text += text
			}
		}
	}
	if !found {
		t.Fatalf("card %s is not on the page", cardID)
	}
	card.visible = strings.Join(strings.Fields(card.visible), " ")
	for i := range card.boxes {
		card.boxes[i].text = strings.Join(strings.Fields(card.boxes[i].text), " ")
	}
	return card
}

func inOrder(text string, parts ...string) bool {
	for _, part := range parts {
		i := strings.Index(text, part)
		if i < 0 {
			return false
		}
		text = text[i+len(part):]
	}
	return true
}

// Each Inbox option is one row (letter, label, recommended, summary, For,
// Against). On a page that can answer, the rows are one native radio group:
// the recommended option starts chosen, "Answer in your own words" is the
// last row, and no row is a button. No command text shows on any card. Every
// page renders one copy button per option, so a page without script can
// still answer; they copy without showing the command.
func TestInboxOptionBoxesShowTheChoiceAndHideCommands(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	ask.Body = "The login page fails on Safari. Which scope?"
	decision := `{"decision":{"recommended":"Full rewrite","why":"It removes the old flow.","if_later":"The login stays broken.","options":[` +
		`{"label":"Small fix","summary":"Patch the cookie flag today.","pros":["Ships today"],"cons":["Old flow stays"]},` +
		`{"label":"Full rewrite","summary":"Move login to the new flow.","pros":["Removes the old flow","One code path"],"cons":["Two weeks of work"]},` +
		`{"label":"Wait","summary":"Do nothing yet."}]}}`
	if err := json.Unmarshal([]byte(decision), &ask.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("Inbox items = %d, want 1", len(m.Inbox.Items))
	}
	cardID := inboxAnchor(m.Inbox.Items[0].ID)
	for _, page := range []struct {
		name, token, tag, mark string
		// head is how a row names its option: the read-only page writes
		// "A · Small fix"; the radio row has the letter in its ring.
		head func(letter, label string) []string
	}{
		{"answerable page", "write-token", "label", "Recommended", func(letter, label string) []string { return []string{letter, label} }},
		{"read-only page", "", "div", "recommended", func(letter, label string) []string { return []string{letter + " · " + label} }},
	} {
		t.Run(page.name, func(t *testing.T) {
			var out strings.Builder
			var err error
			if page.token == "" {
				err = WriteHTML(&out, m, "")
			} else {
				err = writeLiveHTML(&out, m, page.token, "")
			}
			if err != nil {
				t.Fatal(err)
			}
			wantText := [][]string{
				append(page.head("A", "Small fix"), "Patch the cookie flag today.", "For", "Ships today", "Against", "Old flow stays"),
				append(page.head("B", "Full rewrite"), page.mark, "Move login to the new flow.", "For", "Removes the old flow", "One code path", "Against", "Two weeks of work"),
				append(page.head("C", "Wait"), "Do nothing yet."),
			}
			card := readOptionBoxCard(t, out.String(), cardID)
			if page.token != "" {
				// "Answer in your own words" is the last row of the group.
				last := card.boxes[len(card.boxes)-1]
				if len(card.boxes) != len(wantText)+1 || !last.ownWords || last.checked || !strings.HasPrefix(last.text, "Answer in your own words") {
					t.Fatalf("option rows = %+v, want %d options and then the own-words row", card.boxes, len(wantText))
				}
				card.boxes = card.boxes[:len(wantText)]
			}
			if len(card.boxes) != len(wantText) {
				t.Fatalf("option boxes = %+v, want %d", card.boxes, len(wantText))
			}
			for i, box := range card.boxes {
				if !inOrder(box.text, wantText[i]...) {
					t.Errorf("box %d text %q, want in order %q", i, box.text, wantText[i])
				}
				if box.tag != page.tag {
					t.Errorf("box %d is <%s>, want <%s>", i, box.tag, page.tag)
				}
				// A row is a radio input on the page that can answer: it
				// names its option, starts disabled until the live page
				// confirms it is current, and only the recommended one
				// starts chosen.
				if page.token != "" && (!box.radio || box.option != wantText[i][1] || !box.disabled || box.checked != (i == 1)) {
					t.Errorf("row %d = %+v, want a disabled radio for %q, chosen only when recommended", i, box, wantText[i][1])
				}
			}
			if strings.Contains(strings.ToLower(card.boxes[0].text), "recommended") || strings.Contains(card.boxes[1].text, "Choose") {
				t.Errorf("box words are wrong: %q / %q", card.boxes[0].text, card.boxes[1].text)
			}
			if strings.Contains(out.String(), `<button type="button" class="option`) || page.token == "" && strings.Contains(out.String(), "data-option=") {
				t.Error("an option is a button, or the read-only page renders answer controls")
			}
			// The item reads: the question, what a late answer costs, the
			// options, and the agent's reason inside the option it
			// recommends.
			if !inOrder(card.visible, append(append([]string{"The login page fails on Safari.", "If you wait: The login stays broken."}, page.head("A", "Small fix")...), "Full rewrite", "Why lead recommends it: It removes the old flow.", "Wait")...) {
				t.Errorf("card reading order is wrong: %q", card.visible)
			}
			if card.commandField || strings.Contains(card.visible, "amq ") || strings.Contains(out.String(), "Terminal commands") {
				t.Errorf("a command shows on the card: field %t, text %q", card.commandField, card.visible)
			}
			for _, label := range []string{"Full rewrite", "Small fix", "Wait"} {
				if !strings.Contains(card.visible, "Copy answer: "+label) {
					t.Errorf("no copy button for %q on the %s", label, page.name)
				}
			}
		})
	}
}

// Option boxes keep the reference option look at every
// width: line border, 12px radius, 12px 14px padding, ink border on hover and
// when selected, the #F7F5EF selected fill, plain green "recommended", and
// For and Against stacked at 520px. The shared base holds these rules, with
// the chosen look while an answer travels; the Inbox adds the full row width.
func TestInboxOptionBoxStyle(t *testing.T) {
	for _, want := range []string{
		".options { display: grid; gap: 10px; }",
		".option { padding: 12px 14px; text-align: left; border: 1px solid var(--line); border-radius: 12px; background: var(--card); color: var(--ink); }",
		".option:hover { border-color: var(--ink); }",
		".option.selected, [data-delivery] .option.is-chosen { border-color: var(--ink); background: #F7F5EF; }",
		"[data-delivery] .option.is-chosen { border-color: var(--ink); background: #F7F5EF; }",
		".view-inbox .option { width: 100%;",
		".recommended { margin-left: 6px; color: var(--good); font-size: 13px; font-weight: 400; }",
		".pros-cons { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr));",
		"@media (max-width: 520px) {\n  .nav-items, .pros-cons { grid-template-columns: 1fr; }",
	} {
		if !strings.Contains(pageCSS, want) {
			t.Errorf("Inbox CSS lacks %q", want)
		}
	}
}

// servedInbox is a live board with one open question. sent holds what the
// real handler passed on.
type servedInbox struct {
	handler                 http.Handler
	host, token, writeToken string
	item                    string
	sent                    []AnswerRequest
	model                   Model
}

func newServedInbox(t *testing.T) *servedInbox {
	t.Helper()
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	ask.Body = "The login page fails on Safari. Which scope?"
	if err := json.Unmarshal([]byte(`{"decision":{"recommended":"Full rewrite","options":[{"label":"Small fix"},{"label":"Full rewrite"}]}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	return newServedInboxWith(t, ask)
}

// newServedInboxWith serves the one card the projection makes from ask.
func newServedInboxWith(t *testing.T, ask Message) *servedInbox {
	t.Helper()
	s := &servedInbox{token: "test-board-token", host: "127.0.0.1:4100", writeToken: "write-tok"}
	s.model = requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	s.model.Generation = 1
	// The publisher stamps both times; the page judges freshness from them.
	s.model.GeneratedAt, s.model.PublishedAt = requestNow, requestNow
	if len(s.model.Inbox.Items) != 1 {
		t.Fatalf("Inbox items = %d, want 1", len(s.model.Inbox.Items))
	}
	s.item = s.model.Inbox.Items[0].ID
	live := &Live{
		WriteToken: s.writeToken,
		Load:       func() (FileConfig, []string) { return DefaultFileConfig(), nil },
		Build:      func(context.Context, FileConfig) Model { return s.model },
		Now:        func() time.Time { return requestNow }, Logf: func(string, ...any) {}, Ctx: context.Background(),
		Submit: func(_ context.Context, q AnswerRequest) AnswerResult {
			s.sent = append(s.sent, q)
			return AnswerResult{ActionID: q.ActionID, OK: true, ID: "msg-1"}
		},
	}
	live.ReadyBytes = func(_ context.Context, _ Config, generation uint64, _ int64) bool {
		return generation == s.model.Generation
	}
	live.ReadRequests()
	live.Refresh(context.Background())
	s.handler = live.Handler(s.token, s.host)
	return s
}

func (s *servedInbox) page(t *testing.T) string {
	t.Helper()
	page := httptest.NewRecorder()
	s.handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://"+s.host+"/"+s.token+"/", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("GET page = %d", page.Code)
	}
	return page.Body.String()
}

// runServedPage runs scenario on html in the DOM model after the whole page
// script loads, in the page's asset order. The browser is one on a LAN
// address: no clipboard and no secure context. fetch records each request
// in posts and answers with respond(url, options). Timers wait for
// runTimers(mark), which runs those set since mark. go(hash) moves the
// address to a new fragment. The clock stands still at the page's own time
// until a scenario moves now.
func runServedPage(t *testing.T, html, scenario string) string {
	t.Helper()
	return runServedPageIn(t, html, "", scenario)
}

// runServedPageIn is runServedPage in a browser that browser changes before
// the page script loads: the script reads some of the browser, such as its
// passkey support, once at load.
func runServedPageIn(t *testing.T, html, browser, scenario string) string {
	t.Helper()
	raw, err := json.Marshal(html)
	if err != nil {
		t.Fatal(err)
	}
	harness := "const html = " + string(raw) + ";\n" + `const vm = require("vm"), assert = require("assert");
` + domModelJS + `const document = parse(html);
live = document;
document.activeElement = document.body; document.hidden = false;
const stamp = document.getElementById("live-time");
let now = Date.parse(stamp.getAttribute("data-confirmed") || stamp.getAttribute("datetime"));
class Clock extends Date { constructor(...a) { super(...(a.length ? a : [now])); } static now() { return now; } }
const store = {}, storage = {getItem: k => k in store ? store[k] : null, setItem(k, v) { store[k] = v; }, removeItem(k) { delete store[k]; }};
const timers = [], posts = [], errors = [], windowListeners = {};
let respond = () => ({status: 200, body: {ok: true, id: "msg-1"}});
const window = {location: {hash: "#inbox", pathname: "/", search: ""}, isSecureContext: false, sessionStorage: storage, localStorage: storage,
  scrollX: 0, scrollY: 0, scrollTo(){}, clearTimeout(){}, clearInterval(){}, setInterval() { return 0; }, getComputedStyle: () => ({display: "block", overflow: "visible"}),
  addEventListener(name, fn) { (windowListeners[name] = windowListeners[name] || []).push(fn); },
  setTimeout(fn) { timers.push(fn); return timers.length; }, matchMedia: () => ({matches: true, addEventListener(){}})};
// The address changes as a browser's does: history edits it quietly, and a
// new fragment (go) fires hashchange.
function setAddress(next) { const u = new URL(next, "http://board" + window.location.pathname); Object.assign(window.location, {pathname: u.pathname, search: u.search, hash: u.hash}); }
function go(hash) { window.location.hash = hash; (windowListeners.hashchange || []).forEach(fn => fn({type: "hashchange"})); }
const context = {document, window, history: {replaceState(a, b, next) { setAddress(next); }, pushState(a, b, next) { setAddress(next); }}, location: window.location, navigator: {onLine: true},
  console: {error(...a) { errors.push(a.map(String).join(" ")); }, log(){}}, Date: Clock, crypto: require("crypto").webcrypto, TextEncoder, URLSearchParams,
  fetch: async (url, options) => { posts.push({url, options}); const r = respond(url, options); return {ok: r.status < 300, status: r.status, json: async () => r.body}; }};
const settle = () => new Promise(resolve => setImmediate(resolve));
function runTimers(mark) { timers.splice(mark).forEach(fn => fn()); }
` + browser + `
loadPage(SOURCE, context);
assert.deepStrictEqual(errors, [], "the page script logged errors");
(async function () {
` + scenario + `
})().catch(function (err) { console.error(err); process.exit(1); });
`
	return runPageScript(t, harness, pageJS)
}

// answerCardJS names the parts of one answer card for a served-page scenario.
const answerCardJS = `
  const card = key => document.querySelectorAll("[data-question]").find(n => n.dataset.question === key);
  const pick = (row, label) => row.querySelectorAll("[data-option]").find(n => n.dataset.option === label);
  const answers = () => posts.filter(p => p.url === "actions");
  // press presses the bar button and lets the hold end.
  async function press(row) { const mark = timers.length; fire("click", row.querySelector("[data-answer]")); runTimers(mark); await settle(); await settle(); }
  const shown = node => { for (let n = node; n; n = n.parentNode) if (n.hidden) return false; return true; };
`

// Owner report: a refused answer said only "Not sent: ..." under the card
// and left no next step. The card now shows one notice in the place of the
// bar: the title "Not sent", a sentence that says why and that nothing was
// sent, Try again, and one copy button for the chosen answer. Try again sends
// the same answer once more. The Inbox shows no commands, so the copy button
// copies without showing one.
func TestRefusedAnswerOffersTryAgainAndOneCopy(t *testing.T) {
	s := newServedInbox(t)
	want := s.model.Inbox.Items[0].Answer
	var command string
	for _, answer := range want {
		if answer.Label == "answer Small fix" {
			command = answer.Command
		}
	}
	if command == "" {
		t.Fatalf("the question has no command for Small fix: %+v", want)
	}
	runServedPage(t, s.page(t), answerCardJS+`
  respond = () => ({status: 409, body: {reason: "the board could not check that this question is still open"}});
  const row = card(`+strconv.Quote(s.item)+`), to = row.dataset.answerTo;
  const notice = row.querySelector("[data-answer-state]"), retry = row.querySelector("[data-answer-retry]"), copy = row.querySelector("[data-answer-copy]");
  assert.ok(notice.hidden && !shown(retry) && !shown(copy), "the card shows a result before any answer");
  choose(pick(row, "Small fix"));
  await press(row);
  assert.strictEqual(answers().length, 1, "the bar button did not post once");
  assert.strictEqual(row.dataset.delivery, "refused");
  assert.strictEqual(row.querySelector(".answer-state-title").textContent, "Not sent");
  assert.strictEqual(notice.querySelector(".answer-result").textContent, "The board could not check that this question is still open. Nothing reached " + to + ".");
  assert.ok(shown(retry) && retry.textContent === "Try again", "a refused answer has no Try again");
  assert.ok(shown(copy) && copy.textContent === "Copy the command for answer A", "a refused answer has no copy button for the chosen answer: " + copy.textContent);
  assert.strictEqual(copy.dataset.command, `+strconv.Quote(command)+`, "the copy button holds another command");
  assert.ok(notice.querySelector(".answer-note").textContent.startsWith("The command sends the same answer from a terminal"), notice.querySelector(".answer-note").textContent);
  // One state at a time: the notice takes the place of the bar, and the old
  // list of copy links stays hidden.
  assert.ok(row.querySelector("[data-answer-bar]").hidden && !row.querySelector(".answer-hold"), "the bar or the clock shows beside the notice");
  assert.strictEqual(row.querySelector(".card-copy").hidden, true, "the refused card shows every copy link");
  assert.strictEqual(row.querySelectorAll(".cmd, textarea[readonly]").length, 0, "a command shows on the card");

  // Try again sends the refused answer again, at once.
  respond = () => ({status: 200, body: {ok: true, id: "msg-1", recipient: "lead"}});
  fire("click", retry);
  await settle(); await settle();
  assert.strictEqual(answers().length, 2, "Try again did not send");
  assert.strictEqual(answers()[1].options.body, answers()[0].options.body, "Try again sent another answer");
  assert.strictEqual(row.dataset.delivery, "sent");
  assert.ok(notice.hidden, "the notice stayed after the answer was sent");
  fire("click", retry);
  await settle();
  assert.strictEqual(answers().length, 2, "Try again sent a sent answer again");
`)
}

// After an uncertain result the answer may have reached the agent: the card
// says so, offers the thread, and has no control that sends again.
//
// Review finding: the card read the HTTP status before the reply, so an
// unknown result that came with 403 or 409 showed "Not sent ... Nothing
// reached" and offered Try again after the server had saved something. An
// unknown reply is unknown with every status.
func TestUnconfirmedAnswerOffersNoSecondSend(t *testing.T) {
	s := newServedInbox(t)
	for _, status := range []int{http.StatusBadGateway, http.StatusForbidden, http.StatusConflict} {
		runServedPage(t, s.page(t), answerCardJS+`
  respond = () => ({status: `+strconv.Itoa(status)+`, body: {indeterminate: true, check_thread: "amq thread --id p2p/lead__user", reason: "the reply command did not finish"}});
  const row = card(`+strconv.Quote(s.item)+`), to = row.dataset.answerTo;
  await press(row);
  assert.strictEqual(answers().length, 1, "the bar button did not post once");
  assert.strictEqual(row.dataset.delivery, "unconfirmed");
  const notice = row.querySelector("[data-answer-state]");
  assert.strictEqual(row.querySelector(".answer-state-title").textContent, "Not confirmed");
  assert.strictEqual(notice.querySelector(".answer-result").textContent, "The board does not know if " + to + " got answer B. Read the thread before you answer again.");
  const thread = row.querySelector(".check-thread button");
  assert.ok(shown(thread) && thread.dataset.command === "amq thread --id p2p/lead__user", "the thread command is not offered");
  const retry = row.querySelector("[data-answer-retry]"), send = row.querySelector("[data-answer]");
  assert.ok(!shown(retry) && !shown(row.querySelector("[data-answer-copy]")) && !shown(send), "an uncertain answer offers a second send");
  assert.ok(row.querySelectorAll("[data-option], [data-own-words]").every(n => n.disabled), "an uncertain answer left the options open");
  // No press and no key sends it again.
  const mark = timers.length;
  fire("click", retry); fire("click", send);
  fire("keydown", row.querySelector(".item-open > summary"), {key: "Enter"});
  runTimers(mark);
  await settle(); await settle();
  assert.strictEqual(answers().length, 1, "an answer went out again after an uncertain result");
  assert.strictEqual(row.dataset.delivery, "unconfirmed");
`)
	}
}

// Review finding: a permission write recorded the owner's choice, could not
// write the rule, and answered with a plain 409, so the card said "Not sent
// ... Nothing reached" about a saved choice. The server names that result,
// and the card shows it as its own state: the title "Saved, not finished",
// the server's reason, and Try again only when the reply says that a retry is
// right. The options stay open for another choice. The reply here is the one
// that the server gives for such a write; the card reads it the same way for
// every answer.
func TestSavedChoiceThatIsNotFinishedIsNotShownAsNotSent(t *testing.T) {
	s := newServedInbox(t)
	for _, retry := range []bool{true, false} {
		runServedPage(t, s.page(t), answerCardJS+`
  const again = `+strconv.FormatBool(retry)+`;
  respond = () => ({status: 409, body: {reason: "Choice remembered. Auto-mode rule was not verified", outcome: "choice_saved", retry: again}});
  const row = card(`+strconv.Quote(s.item)+`);
  await press(row);
  assert.strictEqual(row.dataset.delivery, "saved");
  const notice = row.querySelector("[data-answer-state]");
  assert.ok(shown(notice) && notice.classList.contains("is-warning") && !notice.classList.contains("is-error"), "a saved choice shows as an error");
  assert.strictEqual(row.querySelector(".answer-state-title").textContent, "Saved, not finished");
  assert.strictEqual(notice.querySelector(".answer-result").textContent, "Choice remembered. Auto-mode rule was not verified.");
  assert.ok(!notice.textContent.includes("Nothing reached") && !notice.textContent.includes("Not sent"), "a saved choice reads as not sent: " + notice.textContent);
  const retry = row.querySelector("[data-answer-retry]");
  assert.strictEqual(shown(retry), again, "Try again does not follow the server's word");
  fire("click", retry);
  await settle(); await settle();
  assert.strictEqual(answers().length, again ? 2 : 1, "Try again did not follow the server's word");
  assert.strictEqual(row.dataset.delivery, "saved");
  // Another choice starts again from the bar.
  assert.ok(row.querySelectorAll("[data-option]").every(n => !n.disabled), "a saved choice locked the options");
  choose(pick(row, "Small fix"));
  assert.ok(row.dataset.delivery === undefined && notice.hidden && shown(row.querySelector("[data-answer]")), "another choice did not return the card to its bar");
`)
	}
}

// Review finding: after "Saved, not finished", a Try again that failed said
// "Not sent ... Nothing reached" about a choice that the board holds. A try
// that starts from the saved state stays "Saved, not finished": a refusal of
// the server or of the page gives the new reason and keeps Try again, and a
// changed question gives its own sentence and no Try again.
func TestFailedRetryOfASavedChoiceStaysSaved(t *testing.T) {
	s := newServedInbox(t)
	runServedPage(t, s.page(t), answerCardJS+`
  respond = () => ({status: 409, body: {reason: "Choice remembered. Auto-mode rule was not verified", outcome: "choice_saved", retry: true}});
  const row = card(`+strconv.Quote(s.item)+`), notice = row.querySelector("[data-answer-state]"), retry = row.querySelector("[data-answer-retry]");
  const line = () => notice.querySelector(".answer-result").textContent;
  await press(row);
  assert.strictEqual(row.dataset.delivery, "saved");
  async function again(why, text, offered, posted) {
    fire("click", retry);
    await settle(); await settle();
    assert.strictEqual(answers().length, posted, why + ": posts");
    assert.strictEqual(row.dataset.delivery, "saved", why + ": the saved choice left its state");
    assert.strictEqual(row.querySelector(".answer-state-title").textContent, "Saved, not finished", why);
    assert.strictEqual(line(), text, why);
    assert.ok(!notice.textContent.includes("Nothing reached") && !notice.classList.contains("is-error"), why + ": a saved choice reads as not sent: " + notice.textContent);
    assert.strictEqual(shown(retry), offered, why + ": Try again");
  }
  respond = () => ({status: 403, body: {reason: "passkey challenge expired"}});
  await again("a refused retry", "Passkey challenge expired.", true, 2);
  context.navigator.onLine = false;
  await again("a retry with no network", "The board server did not answer.", true, 2);
  context.navigator.onLine = true;
  respond = () => ({status: 409, body: {reason: "answer does not match the current options", outcome: "changed"}});
  await again("a retry on a changed question", "The question changed. Reload the page.", false, 3);
`)
}

// Review finding: the browser's Back put an earlier choice into the form
// after the page drew the bar, with no event. The bar named one answer and
// its button sent another. The button sends only what the bar names: when the
// form holds another answer, the press draws the bar again and sends nothing.
// The page draws the bars again when it is shown, and the answer inputs ask
// the browser not to put values back.
func TestBarButtonSendsOnlyTheAnswerThatTheBarNames(t *testing.T) {
	s := newServedInbox(t)
	html := s.page(t)
	radios := strings.Split(html, `<input type="radio" `)[1:]
	if len(radios) == 0 {
		t.Fatal("the served Inbox has no answer radio")
	}
	for _, radio := range radios {
		if tag, _, _ := strings.Cut(radio, ">"); !strings.Contains(tag, ` autocomplete="off"`) {
			t.Errorf("an answer radio lets the browser put its value back: %s", tag)
		}
	}
	if strings.Contains(html, `<textarea rows="3" aria-label`) {
		t.Error("an answer text box lets the browser put its value back")
	}
	runServedPage(t, html, answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`), send = row.querySelector("[data-answer]"), say = row.querySelector("[data-answer-say]");
  const small = pick(row, "Small fix"), rewrite = pick(row, "Full rewrite");
  // The browser puts back an earlier choice. It fires no event.
  const restore = () => { small.checked = true; rewrite.checked = false; };
  restore();
  assert.strictEqual(send.textContent, "Send answer B");
  const mark = timers.length;
  fire("click", send);
  runTimers(mark);
  await settle(); await settle();
  assert.strictEqual(answers().length, 0, "the button sent an answer that the bar did not name");
  assert.ok(row.dataset.delivery === undefined && !row.querySelector(".answer-hold"), "the press started an answer");
  assert.ok(send.textContent === "Send answer A" && say.textContent.startsWith("Sends Small fix to "), "the bar does not name what the form holds: " + send.textContent);
  // The next press sends what the bar names now.
  await press(row);
  assert.strictEqual(answers().length, 1);
  assert.strictEqual(JSON.parse(answers()[0].options.body).option, "Small fix");
`)
	runServedPage(t, html, answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`), send = row.querySelector("[data-answer]");
  pick(row, "Small fix").checked = true; pick(row, "Full rewrite").checked = false;
  (windowListeners.pageshow || []).forEach(fn => fn({type: "pageshow", persisted: false}));
  assert.strictEqual(send.textContent, "Send answer A", "the shown page does not draw the bar from the form");
`)
}

// Review finding: at a phone width the clock takes the place of the bar, so
// the second press of a double press on "Send answer" landed on "Send now"
// or on "Undo". Both ignore a press in the first half second of the clock,
// and work after it.
func TestHoldIgnoresTheSecondPressOfADoublePress(t *testing.T) {
	s := newServedInbox(t)
	runServedPage(t, s.page(t), answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`);
  fire("click", row.querySelector("[data-answer]"));
  const undo = row.querySelector("[data-undo-answer]"), sendNow = row.querySelector("[data-send-now]");
  fire("click", sendNow);
  await settle(); await settle();
  assert.strictEqual(answers().length, 0, "the second press of a double press sent the answer at once");
  fire("click", undo);
  assert.ok(row.dataset.delivery === "holding" && row.querySelector(".answer-hold"), "the second press of a double press stopped the answer");
  now += 499;
  fire("click", sendNow);
  await settle(); await settle();
  assert.strictEqual(answers().length, 0, "Send now took a press before the half second ended");
  now += 1;
  fire("click", sendNow);
  await settle(); await settle();
  assert.strictEqual(answers().length, 1, "Send now does not send after the half second");
  assert.strictEqual(row.dataset.delivery, "sent");
`)
}

// Copy buttons show no command. When a browser cannot copy (a LAN address
// has no clipboard), and only then, the command shows, selected in one field under its button, with one plain
// sentence; a second failure reuses that field, and another button gets
// its own.
func TestCopyFallbackShowsTheCommandOnlyWhenCopyFails(t *testing.T) {
	s := newServedInbox(t)
	var static strings.Builder
	if err := WriteHTML(&static, s.model, ""); err != nil {
		t.Fatal(err)
	}
	runServedPage(t, static.String(), `
  const announce = document.getElementById("announce");
  const button = document.querySelector("#inbox .owner-item .card-copy button.copy");
  assert.ok(button && button.textContent === "Copy answer: Full rewrite", "the read-only card has no copy button");
  assert.strictEqual(document.querySelector(".copy-fallback"), null, "the command showed before any copy");
  fire("click", button);
  const fallback = button.nextElementSibling;
  assert.ok(fallback && fallback.classList.contains("copy-fallback"), "a failed copy showed no command");
  const field = fallback.querySelector("textarea");
  assert.strictEqual(field.value, button.getAttribute("data-command"), "the field holds the wrong command");
  assert.ok(field.readOnly && field.textSelected && document.activeElement === field, "the command is not selected for copying");
  assert.strictEqual(field.getAttribute("aria-label"), "Command to copy", "the field has no name");
  // This answer runs from the project folder: only now does the page say so.
  assert.strictEqual(fallback.querySelector("label").nodes[0], "This browser cannot copy here. Select the command and copy it yourself. Run it from the project folder.");
  assert.ok(button.classList.contains("is-failed"), "the button does not show the failure");
  assert.strictEqual(announce.textContent, "Copy did not work in this browser. The command is selected.");
  fire("click", button);
  assert.strictEqual(document.querySelectorAll(".copy-fallback").length, 1, "a second failure added a second field");

  // No page shows a command in a field, so each button gets its own field:
  // a second command never overwrites the first.
  const other = Array.from(document.querySelectorAll("#inbox button.copy")).find(b => b.getAttribute("data-command") !== button.getAttribute("data-command"));
  assert.ok(other, "the fixture has no second copy command");
  fire("click", other);
  assert.strictEqual(document.querySelectorAll(".copy-fallback").length, 2, "a second command reused the first field");
  assert.strictEqual(field.value, button.getAttribute("data-command"), "a second failure overwrote the first command");
  assert.strictEqual(other.nextElementSibling.querySelector("textarea").value, other.getAttribute("data-command"), "the second field holds the wrong command");
`)
}

// The whole page script runs on the served page in the page's asset order,
// so a load order that breaks the page fails here:
// the page reads heading, line, search, one chip row, cards. A press on an
// option chooses it and sends nothing; the one bar button sends the chosen
// answer after the hold, Undo stops it, and the real handler takes the one
// request.
func TestServedInboxSendsTheChosenAnswerFromTheBar(t *testing.T) {
	s := newServedInbox(t)
	html := s.page(t)
	start := strings.Index(html, `<section class="view view-inbox" id="inbox"`)
	if start < 0 {
		t.Fatal("the page has no Inbox")
	}
	inbox := html[start:]
	if end := strings.Index(inbox[1:], `<section class="view`); end >= 0 {
		inbox = inbox[:end+1]
	}
	if !inOrder(inbox, `<h1 id="heading-inbox">Inbox</h1>`, `<p class="lead"><b>1 waits on you.</b>`, `<div class="tabs" role="navigation" aria-label="Inbox">`,
		`<input type="search" class="search view-search" id="inbox-search"`, `<article class="owner-item"`) {
		t.Error("the Inbox does not read heading, lead fact, tabs, search, items")
	}
	// A short Inbox of one team has no filter.
	if rows := strings.Count(inbox, `class="chips`); rows != 0 {
		t.Errorf("the Inbox has %d chip rows, want none", rows)
	}
	card := readOptionBoxCard(t, html, inboxAnchor(s.item))
	if card.commandField || strings.Contains(card.visible, "amq ") {
		t.Errorf("the card shows a command: field %t, text %q", card.commandField, card.visible)
	}
	out := runServedPage(t, html, answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`);
  assert.ok(row, "the card does not name its question");
  assert.strictEqual(row.querySelector(".card-copy").hidden, true, "a page that can answer showed the copy buttons");
  const to = row.dataset.answerTo, send = row.querySelector("[data-answer]"), say = row.querySelector("[data-answer-say]");
  const rewrite = pick(row, "Full rewrite"), small = pick(row, "Small fix");
  assert.ok(rewrite && !rewrite.disabled && !small.disabled, "the live page did not enable the options");
  // The recommended option starts chosen, and the bar says what one press sends.
  assert.ok(rewrite.checked && !small.checked, "the recommended option does not start chosen");
  assert.strictEqual(send.textContent, "Send answer B");
  assert.strictEqual(say.textContent, "Sends Full rewrite to " + to + ". You can undo for 15\u00a0s.");

  // A press on an option chooses it and sends nothing.
  const mark = timers.length;
  choose(small);
  runTimers(mark);
  await settle();
  assert.ok(small.checked && !rewrite.checked, "the pressed option is not the chosen one");
  assert.ok(answers().length === 0 && row.dataset.delivery === undefined && !row.querySelector(".answer-hold"), "a press on an option started an answer");
  assert.ok(send.textContent === "Send answer A" && !send.disabled, "the bar does not name the chosen answer: " + send.textContent);

  // The bar button starts the hold: the clock takes the place of the bar.
  const held = timers.length;
  fire("click", send);
  assert.strictEqual(row.dataset.delivery, "holding");
  assert.strictEqual(row.querySelector(".answer-hold-title").textContent, "Sending answer A in 15\u00a0s");
  const undo = row.querySelector("[data-undo-answer]");
  assert.ok(undo && row.querySelector("[data-send-now]") && document.activeElement === undo, "the hold has no Undo and Send now, or Undo has no focus");
  assert.ok(row.querySelector("[data-answer-bar]").hidden && small.disabled, "the bar or the options stay open during the hold");
  // Undo stops it: nothing is sent when the clock would have ended.
  now += 500;
  fire("click", undo);
  runTimers(held);
  await settle();
  assert.strictEqual(answers().length, 0, "Undo did not stop the answer");
  assert.ok(row.dataset.delivery === undefined && !row.querySelector(".answer-hold"), "the hold stayed after Undo");
  assert.ok(small.checked && !small.disabled && document.activeElement === send, "Undo lost the chosen option or the focus");
  assert.strictEqual(say.textContent, "Stopped. Nothing was sent.");

  // The next press sends once when the hold ends, and the card folds to a receipt.
  await press(row);
  assert.strictEqual(answers().length, 1, "the bar button did not post once");
  assert.strictEqual(row.dataset.delivery, "sent");
  const receipt = row.querySelector("[data-answer-receipt]");
  assert.ok(row.classList.contains("is-folded") && !receipt.hidden, "the sent card did not fold to its receipt");
  const line = receipt.querySelector(".answer-receipt-line").textContent;
  assert.ok(/^You answered A · Small fix at \d\d:\d\d\. Delivered to /.test(line) && line.endsWith("It moves to Answered at the next update."), line);
  await press(row);
  fire("keydown", row.querySelector(".item-open > summary"), {key: "Enter"});
  await settle();
  assert.strictEqual(answers().length, 1, "a sent answer was sent again");
  process.stdout.write("\n" + JSON.stringify({method: answers()[0].options.method, headers: answers()[0].options.headers, body: answers()[0].options.body}));
`)
	var posted struct {
		Method  string
		Headers map[string]string
		Body    string
	}
	if err := json.Unmarshal([]byte(out[strings.LastIndex(out, "\n")+1:]), &posted); err != nil {
		t.Fatalf("the page request: %v\n%s", err, out)
	}
	// The browser adds Origin; the page adds the rest.
	req := httptest.NewRequest(posted.Method, "http://"+s.host+"/"+s.token+"/actions", strings.NewReader(posted.Body))
	req.Header.Set("Origin", "http://"+s.host)
	for k, v := range posted.Headers {
		req.Header.Set(k, v)
	}
	reply := httptest.NewRecorder()
	s.handler.ServeHTTP(reply, req)
	if reply.Code != http.StatusOK || len(s.sent) != 1 || s.sent[0].Item != s.item || s.sent[0].Option != "Small fix" || s.sent[0].Text != "" {
		t.Fatalf("answer = %d %s, sent %+v", reply.Code, reply.Body.String(), s.sent)
	}
}

// A review card answers from the page with the same rows and bar. Approve
// posts the option alone and has no text box. Request changes needs the
// owner's words: with an empty box the bar cannot send and says so, and with
// words it posts the option and the words. "Answer in your own words" posts
// the words alone. The real handler passes each post on.
func TestServedReviewCardAnswersFromThePage(t *testing.T) {
	ask := requestMessage("review", format.KindReviewRequest, "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	// press chooses option ("" is the own-words row), types words in its
	// text box, and presses the bar button. It returns the bar's line when
	// nothing was posted.
	press := func(t *testing.T, option, words string) string {
		t.Helper()
		s := newServedInboxWith(t, ask)
		html := s.page(t)
		out := runServedPage(t, html, answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`);
  assert.ok(row, "the review card does not answer on the page");
  const option = `+strconv.Quote(option)+`, words = `+strconv.Quote(words)+`;
  const input = option ? pick(row, option) : row.querySelector("[data-own-words]");
  assert.ok(input && !input.disabled, "the live page did not enable the review answer");
  assert.ok(row.querySelectorAll("[data-option], [data-own-words]").every(n => !n.checked), "a review starts with an answer chosen");
  choose(input);
  const field = input.closest(".option").querySelector("textarea");
  assert.strictEqual(!!field, option !== `+strconv.Quote(reviewApprove)+`, "only Approve has no text box");
  if (field) { field.value = words; fire("input", field); }
  const send = row.querySelector("[data-answer]");
  const off = send.disabled;
  await press(row);
  const sent = answers();
  const answered = document.querySelector("[data-inbox-panel=answered] .empty");
  process.stdout.write("\n" + JSON.stringify({off, say: row.querySelector("[data-answer-say]").textContent, receipt: row.querySelector(".answer-receipt-line").textContent, answered: answered ? answered.textContent : "", body: sent.length ? sent[0].options.body : "", headers: sent.length ? sent[0].options.headers : {}, count: sent.length}));
`)
		var got struct {
			Off                          bool
			Say, Receipt, Answered, Body string
			Headers                      map[string]string
			Count                        int
		}
		if err := json.Unmarshal([]byte(out[strings.LastIndex(out, "\n")+1:]), &got); err != nil {
			t.Fatalf("the page request: %v\n%s", err, out)
		}
		if got.Count == 0 {
			if !got.Off {
				t.Errorf("%s: the bar button is open with nothing to send", option)
			}
			return got.Say
		}
		req := httptest.NewRequest(http.MethodPost, "http://"+s.host+"/"+s.token+"/actions", strings.NewReader(got.Body))
		req.Header.Set("Origin", "http://"+s.host)
		for k, v := range got.Headers {
			req.Header.Set(k, v)
		}
		reply := httptest.NewRecorder()
		s.handler.ServeHTTP(reply, req)
		if reply.Code != http.StatusOK || got.Count != 1 || len(s.sent) != 1 || s.sent[0].Item != s.item || s.sent[0].Option != option || s.sent[0].Text != words {
			t.Fatalf("%q: answer = %d %s, posts %d, sent %+v", option, reply.Code, reply.Body.String(), got.Count, s.sent)
		}
		// Answered lists questions only, so a sent review says where it goes.
		if !strings.HasPrefix(got.Receipt, "You answered ") || !strings.HasSuffix(got.Receipt, "The review leaves the Inbox at the next update.") {
			t.Errorf("%q: the sent review says %q", option, got.Receipt)
		}
		// Review finding: after a review answer, the empty Answered panel said
		// "No answers yet", as if the answer was lost. It names questions
		// only and says where an answered review goes.
		if want := "No answered questions in the last 12 hours.Your answers to questions show up here. A review that you answer leaves the Inbox."; got.Answered != want {
			t.Errorf("%q: the empty Answered panel says %q, want %q", option, got.Answered, want)
		}
		return ""
	}
	press(t, reviewApprove, "")
	if said := press(t, reviewRequestChanges, ""); said != "Write what to change first." {
		t.Errorf("Request changes with no words posted, or said %q", said)
	}
	press(t, reviewRequestChanges, "Add a test for the empty list.")
	if said := press(t, "", "  "); said != "Write your answer first." {
		t.Errorf("own words with an empty box posted, or said %q", said)
	}
	press(t, "", "Ship it after the rename.")

	// A review answered elsewhere folds to one line, offers no terminal
	// answer and no second send.
	s := newServedInboxWith(t, ask)
	runServedPage(t, s.page(t), answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`);
  const changes = pick(row, `+strconv.Quote(reviewRequestChanges)+`);
  choose(changes);
  const field = changes.closest(".option").querySelector("textarea");
  field.value = "Add a test for the empty list."; fire("input", field);
  respond = () => ({status: 409, body: {reason: "question is no longer open", outcome: "closed"}});
  await press(row);
  assert.strictEqual(answers().length, 1, "Request changes did not post once");
  assert.strictEqual(row.dataset.delivery, "closed");
  const receipt = row.querySelector("[data-answer-receipt]");
  assert.ok(row.classList.contains("is-folded") && !receipt.hidden, "the closed review did not fold");
  assert.strictEqual(receipt.querySelector(".answer-receipt-line").textContent, "Answered or closed in another place. Nothing was sent from this page.");
  assert.ok(receipt.querySelector(".answer-check").hidden, "a closed review shows the sent mark");
  // Review finding: the closed card said "Update the board.", but the page
  // had no such control and its automatic update waits while the box has
  // words. The card now has the control.
  const update = receipt.querySelector("[data-retry]");
  assert.ok(!update.hidden && update.textContent === "Update the page", "a closed review has no way to update the page");
  assert.ok(!shown(row.querySelector("[data-answer-retry]")) && !shown(row.querySelector("[data-answer-copy]")), "a closed review offers a second send");
  assert.strictEqual(row.querySelector(".card-copy").hidden, true, "a closed review shows its copy buttons");
  await press(row);
  assert.strictEqual(answers().length, 1, "a closed review was sent again");
`)
}

// domModelJS is a small DOM for page-script tests. It parses served HTML,
// matches the selectors the page scripts use, and keeps the browser's split
// of current and default form state. The harness defines vm.
const domModelJS = `let live = null;
const voids = ["area","base","br","col","embed","hr","img","input","link","meta","source","track","wbr"];
const decode = s => s.replace(/&#(\d+);/g, (_, n) => String.fromCharCode(n)).replace(/&#x([0-9a-f]+);/gi, (_, n) => String.fromCharCode(parseInt(n, 16))).replace(/&quot;/g, '"').replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&amp;/g, "&");
const kebab = s => s.replace(/[A-Z]/g, c => "-" + c.toLowerCase());
class Node {
  constructor(tag) {
    this.tagName = tag.toUpperCase(); this.attrs = {}; this.nodes = []; this.parentNode = null; this.listeners = {}; this.style = {setProperty(){}, removeProperty(){}};
    this.dataset = new Proxy(this, {get: (n, k) => n.attrs["data-" + kebab(String(k))], set: (n, k, v) => { n.attrs["data-" + kebab(k)] = String(v); return true; }, deleteProperty: (n, k) => delete n.attrs["data-" + kebab(k)]});
    const node = this, names = () => (node.attrs.class || "").split(/\s+/).filter(Boolean);
    this.classList = {contains: c => names().includes(c), add(...c) { node.attrs.class = names().concat(c).join(" "); }, remove(...c) { node.attrs.class = names().filter(x => !c.includes(x)).join(" "); }, toggle(c, on) { if (on === undefined) on = !this.contains(c); this.remove(c); if (on) this.add(c); return on; }};
  }
  get children() { return this.nodes.filter(n => n instanceof Node); }
  get textContent() { return this.nodes.map(n => n instanceof Node ? n.textContent : n).join(""); }
  set textContent(v) { this.nodes = v ? [String(v)] : []; }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  removeAttribute(k) { delete this.attrs[k]; }
  hasAttribute(k) { return k in this.attrs; }
  insert(index, child) { if (!(child instanceof Node)) { this.nodes.splice(index, 0, String(child)); return child; } child.remove(); child.parentNode = this; this.nodes.splice(index, 0, child); return child; }
  appendChild(child) { return this.insert(this.nodes.length, child); }
  after(node) { this.parentNode.insert(this.parentNode.nodes.indexOf(this) + 1, node); }
  replaceWith(node) { const parent = this.parentNode, index = parent.nodes.indexOf(this); this.remove(); parent.insert(index, node); }
  remove() {
    // A removed node loses the focus to the body, as in a browser.
    if (live && this.contains(live.activeElement)) live.activeElement = live.body;
    if (this.parentNode) { this.parentNode.nodes = this.parentNode.nodes.filter(n => n !== this); this.parentNode = null; }
  }
  replaceChildren() { this.nodes = []; }
  append(...items) { items.forEach(item => item instanceof Node ? this.appendChild(item) : this.nodes.push(String(item))); }
  select() { this.textSelected = true; }
  get parentElement() { return this.parentNode && this.parentNode.tagName !== "DOCUMENT" ? this.parentNode : null; }
  get nextElementSibling() { const all = this.parentNode.children; return all[all.indexOf(this) + 1] || null; }
  cloneNode() { const copy = new Node(this.tagName); copy.source = this; return copy; }
  isEqualNode() { return false; }
  contains(node) { for (; node; node = node.parentNode) if (node === this) return true; return false; }
  all() { return this.children.flatMap(n => [n, ...n.all()]); }
  matches(selector) { return selector.split(",").some(part => matchPath(this, part.trim().replace(/\s*>\s*/g, " > ").split(/\s+/))); }
  closest(s) { let n = this; while (n && !n.matches(s)) n = n.parentNode; return n; }
  querySelectorAll(s) { return this.all().filter(n => n.matches(s)); }
  querySelector(s) { return this.querySelectorAll(s)[0] || null; }
  addEventListener(name, fn) { (this.listeners[name] = this.listeners[name] || []).push(fn); }
  focus() { document.activeElement = this; }
  getClientRects() { return []; }
  getBoundingClientRect() { return {top: 0}; }
  scrollIntoView() {}
  get checked() { return this.isChecked === undefined ? this.defaultChecked : this.isChecked; }
  set checked(on) {
    if (on && this.type === "radio") { let top = this; while (top.parentNode) top = top.parentNode; top.all().filter(n => n.type === "radio" && n.name === this.name).forEach(n => { n.isChecked = false; }); }
    this.isChecked = !!on;
  }
  get options() { return this.all().filter(n => n.tagName === "OPTION"); }
  get selected() { const select = this.closest("select"); return select ? select.options[select.selectedIndex] === this : !!this.isSelected; }
  set selected(on) { this.isSelected = !!on; }
  get selectedIndex() {
    if (this.noSelection) return -1;
    const options = this.options, last = test => options.reduce((found, o, i) => test(o) ? i : found, -1);
    const chosen = last(o => o.isSelected === true), initial = last(o => o.isSelected === undefined && o.defaultSelected);
    return chosen >= 0 ? chosen : initial >= 0 ? initial : options.length ? 0 : -1;
  }
  set selectedIndex(index) { this.noSelection = index < 0; this.options.forEach((o, i) => { o.isSelected = i === index; }); }
  get defaultValue() { return this.tagName === "TEXTAREA" ? this.textContent : this.attrs.value || ""; }
  set defaultValue(v) { if (this.tagName === "TEXTAREA") this.textContent = v; else this.attrs.value = String(v); }
  get value() {
    if (this.tagName === "SELECT") { const o = this.options[this.selectedIndex]; return o ? o.value : ""; }
    if (this.tagName === "OPTION") return "value" in this.attrs ? this.attrs.value : this.textContent;
    return this.current === undefined ? this.defaultValue : this.current;
  }
  set value(v) {
    if (this.tagName === "SELECT") this.selectedIndex = this.options.findIndex(o => o.value === v);
    else if (this.tagName === "OPTION" || this.type === "radio") this.attrs.value = String(v);
    else this.current = String(v);
  }
}
for (const [property, attribute] of Object.entries({id: "id", className: "class", name: "name", title: "title", dateTime: "datetime", type: "type"}))
  Object.defineProperty(Node.prototype, property, {get() { return this.attrs[attribute] || ""; }, set(v) { this.attrs[attribute] = String(v); }});
for (const [property, attribute] of Object.entries({hidden: "hidden", disabled: "disabled", readOnly: "readonly", open: "open", defaultChecked: "checked", defaultSelected: "selected"}))
  Object.defineProperty(Node.prototype, property, {get() { return attribute in this.attrs; }, set(on) { if (on) this.attrs[attribute] = ""; else delete this.attrs[attribute]; }});
function matchPath(node, path) {
  if (!matchOne(node, path[path.length - 1])) return false;
  if (path.length === 1) return true;
  if (path[path.length - 2] === ">") return !!node.parentNode && matchPath(node.parentNode, path.slice(0, -2));
  for (let up = node.parentNode; up; up = up.parentNode) if (matchPath(up, path.slice(0, -1))) return true;
  return false;
}
function matchOne(node, selector) {
  const parts = selector.match(/:not\([^)]*\)|:[\w-]+|\[[^\]]*\]|[#.]?[\w-]+/g) || [];
  return parts.length > 0 && parts.every(part => {
    if (part.startsWith(":not(")) return !matchOne(node, part.slice(5, -1));
    if (part[0] === ":") return false;
    if (part[0] === "#") return node.id === part.slice(1);
    if (part[0] === ".") return node.classList.contains(part.slice(1));
    if (part[0] === "[") { const [, key, , quoted, bare] = part.match(/^\[([\w-]+)(=(?:"([^"]*)"|([\w-]+)))?\]$/) || []; const value = quoted === undefined ? bare : quoted; return !!key && key in node.attrs && (value === undefined || node.attrs[key] === value); }
    return node.tagName === part.toUpperCase();
  });
}
function parse(source) {
  const top = new Node("document"), token = /<!--[^]*?-->|<!doctype[^>]*>|<\/([\w-]+)\s*>|<([\w-]+)((?:\s+[^\s=>\/]+(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+))?)*)\s*(\/?)>|([^<]+|<)/gi;
  let at = top, m;
  while ((m = token.exec(source))) {
    if (m[1]) { let n = at; while (n !== top && n.tagName !== m[1].toUpperCase()) n = n.parentNode; if (n !== top) at = n.parentNode; }
    else if (m[2]) {
      const node = new Node(m[2]);
      for (const a of m[3].matchAll(/([^\s=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|(\S+)))?/g)) node.attrs[a[1].toLowerCase()] = decode(a[2] || a[3] || a[4] || "");
      at.appendChild(node);
      if (/^(script|style)$/i.test(m[2])) { const end = source.indexOf("</" + m[2], token.lastIndex); node.nodes = [source.slice(token.lastIndex, end)]; token.lastIndex = end; }
      if (!m[4] && !voids.includes(m[2].toLowerCase())) at = node;
    } else if (m[5]) at.nodes.push(decode(m[5]));
  }
  top.documentElement = top.children.find(n => n.tagName === "HTML");
  top.body = top.querySelector("body"); top.title = top.querySelector("title").textContent;
  top.getElementById = id => top.all().find(n => n.id === id) || null;
  top.createElement = tag => new Node(tag);
  top.createTextNode = text => String(text);
  return top;
}
// fire sends an event from target up through its parents; more adds fields
// such as key.
function fire(name, target, more) { let stopped = false; for (let n = target; n; n = n.parentNode) (n.listeners[name] || []).forEach(fn => fn.call(n, Object.assign({type: name, target, preventDefault(){}, stopPropagation(){}}, more))); }
// choose is a press on a radio input: the browser checks it, then tells the page.
function choose(input) { fire("click", input); input.checked = true; fire("change", input); }
// loadPage runs the page script on document as a browser does: while the
// page is loading, then DOMContentLoaded.
function loadPage(source, context) {
  context.document.readyState = "loading";
  vm.runInNewContext(source, context);
  context.document.readyState = "interactive";
  (context.document.listeners.DOMContentLoaded || []).forEach(fn => fn.call(context.document, {type: "DOMContentLoaded"}));
}
`
