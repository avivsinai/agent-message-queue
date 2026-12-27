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

type optionBox struct {
	tag, option string
	disabled    bool
	text        string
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
				_, disabled := attrs["disabled"]
				card.boxes = append(card.boxes, optionBox{tag: f.tag, option: attrs["data-option"], disabled: disabled})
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

// Each Inbox option is one box (letter and label, recommended,
// summary, For, Against); the box itself is the answer button on a page that
// can answer; no command text shows on any card. Every page renders one copy
// button per option, so a page without script can still answer; they copy
// without showing the command.
func TestInboxOptionBoxesShowTheChoiceAndHideCommands(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	ask.Body = "The login page fails on Safari. Which scope?"
	decision := `{"decision":{"recommended":"Full rewrite","why":"It removes the old flow.","options":[` +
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
	wantText := [][]string{
		{"A · Small fix", "Patch the cookie flag today.", "For", "Ships today", "Against", "Old flow stays"},
		{"B · Full rewrite", "recommended", "Move login to the new flow.", "For", "Removes the old flow", "One code path", "Against", "Two weeks of work"},
		{"C · Wait", "Do nothing yet."},
	}
	for _, page := range []struct {
		name, token, tag string
	}{{"answerable page", "write-token", "button"}, {"read-only page", "", "div"}} {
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
			card := readOptionBoxCard(t, out.String(), cardID)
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
			}
			if strings.Contains(card.boxes[0].text, "recommended") || strings.Contains(card.boxes[1].text, "Choose") {
				t.Errorf("box words are wrong: %q / %q", card.boxes[0].text, card.boxes[1].text)
			}
			if page.token != "" {
				// The box is the answer button: it posts the option label, and it
				// starts disabled until the live page confirms it is current.
				if card.boxes[1].option != "Full rewrite" || !card.boxes[1].disabled {
					t.Errorf("answer box = %+v, want data-option Full rewrite, disabled until enabled", card.boxes[1])
				}
			} else if strings.Contains(out.String(), "data-option=") || strings.Contains(out.String(), `<button type="button" class="option`) {
				t.Error("read-only page renders option buttons")
			}
			if !inOrder(card.visible, "The login page fails on Safari.", "A · Small fix", "C · Wait", "Why the recommendation: It removes the old flow.") {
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
// address to a new fragment.
func runServedPage(t *testing.T, html, scenario string) string {
	t.Helper()
	raw, err := json.Marshal(html)
	if err != nil {
		t.Fatal(err)
	}
	harness := "const html = " + string(raw) + ";\n" + `const vm = require("vm"), assert = require("assert");
` + domModelJS + `const document = parse(html);
document.activeElement = document.body; document.hidden = false;
const stamp = document.getElementById("live-time");
const now = Date.parse(stamp.getAttribute("data-confirmed") || stamp.getAttribute("datetime"));
class Clock extends Date { constructor(...a) { super(...(a.length ? a : [now])); } static now() { return now; } }
const store = {}, storage = {getItem: k => k in store ? store[k] : null, setItem(k, v) { store[k] = v; }, removeItem(k) { delete store[k]; }};
const timers = [], posts = [], errors = [], windowListeners = {};
let respond = () => ({status: 200, body: {ok: true, id: "msg-1"}});
const window = {location: {hash: "#inbox", pathname: "/", search: ""}, isSecureContext: false, sessionStorage: storage, localStorage: storage,
  scrollX: 0, scrollY: 0, scrollTo(){}, clearTimeout(){}, setInterval() { return 0; }, getComputedStyle: () => ({display: "block", overflow: "visible"}),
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
loadPage(SOURCE, context);
assert.deepStrictEqual(errors, [], "the page script logged errors");
(async function () {
` + scenario + `
})().catch(function (err) { console.error(err); process.exit(1); });
`
	return runPageScript(t, harness, pageJS)
}

// The Inbox shows no commands, so a refused send still leaves the owner a
// way to answer: a refused answer shows the card's copy buttons, and its note says to copy and run the answer, not to open a
// Terminal commands section that no longer exists.
func TestRefusedAnswerShowsCopyButtons(t *testing.T) {
	s := newServedInbox(t)
	runServedPage(t, s.page(t), `
  respond = () => ({status: 409, body: {reason: "the question is closed"}});
  const row = document.querySelector("[data-question]");
  const copies = row.querySelector(".card-copy");
  assert.strictEqual(copies.hidden, true, "a page that can answer showed the copy buttons");
  const mark = timers.length;
  fire("click", row.querySelectorAll("[data-option]").find(n => n.dataset.option === "Full rewrite"));
  runTimers(mark);
  await settle(); await settle();
  assert.strictEqual(posts.filter(p => p.url === "actions").length, 1, "the box did not post once");
  assert.strictEqual(copies.hidden, false, "a refused answer left the copy buttons hidden");
  assert.strictEqual(row.querySelector(".answer-result").textContent, "Not sent: the question is closed.");
  const note = row.querySelector(".answer-note").textContent;
  assert.ok(note.startsWith("Copy the answer and run it in your terminal."), note);
  assert.ok(!note.includes("Terminal commands"), note);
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
// the page reads heading, line, search, one chip row, cards; pressing an
// option box makes one request, and the real handler takes that request.
func TestServedInboxAnswersFromAnOptionBox(t *testing.T) {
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
	if !inOrder(inbox, `<header><h1 id="heading-inbox">Inbox</h1><p class="subline">`, `<input type="search" class="search view-search" id="inbox-search"`,
		`<div class="chips" role="group" aria-label="Filter">`, `<article class="card owner-item"`) {
		t.Error("the Inbox does not read heading, line, search, chip row, cards")
	}
	if rows := strings.Count(inbox, `class="chips`); rows != 1 {
		t.Errorf("the Inbox has %d chip rows, want 1", rows)
	}
	card := readOptionBoxCard(t, html, inboxAnchor(s.item))
	if card.commandField || strings.Contains(card.visible, "amq ") {
		t.Errorf("the card shows a command: field %t, text %q", card.commandField, card.visible)
	}
	out := runServedPage(t, html, `
  const row = document.querySelectorAll("[data-question]").find(n => n.dataset.question === "`+s.item+`");
  assert.ok(row, "the card does not name its question");
  assert.strictEqual(row.querySelector(".card-copy").hidden, true, "a page that can answer showed the copy buttons");
  const box = row.querySelectorAll("[data-option]").find(n => n.dataset.option === "Full rewrite");
  assert.ok(box && !box.disabled, "the live page did not enable the option box");
  const mark = timers.length;
  fire("click", box);
  runTimers(mark);
  await settle(); await settle();
  const sent = posts.filter(p => p.url === "actions");
  assert.strictEqual(sent.length, 1, "pressing the box did not post once");
  process.stdout.write("\n" + JSON.stringify({method: sent[0].options.method, headers: sent[0].options.headers, body: sent[0].options.body}));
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
	if reply.Code != http.StatusOK || len(s.sent) != 1 || s.sent[0].Item != s.item || s.sent[0].Option != "Full rewrite" {
		t.Fatalf("answer = %d %s, sent %+v", reply.Code, reply.Body.String(), s.sent)
	}
}

// A review card answers from the page. Approve posts the option alone.
// Request changes needs the owner's words: with an empty box it posts
// nothing and says so, and with words it posts the option and the words.
// The real handler passes each post on.
func TestServedReviewCardAnswersFromThePage(t *testing.T) {
	ask := requestMessage("review", format.KindReviewRequest, "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	press := func(t *testing.T, option, words string) string {
		t.Helper()
		s := newServedInboxWith(t, ask)
		html := s.page(t)
		out := runServedPage(t, html, `
  const row = document.querySelectorAll("[data-question]").find(n => n.dataset.question === "`+s.item+`");
  assert.ok(row, "the review card does not answer on the page");
  const box = row.querySelectorAll("[data-option]").find(n => n.dataset.option === `+strconv.Quote(option)+`);
  assert.ok(box && !box.disabled, "the live page did not enable the review answer");
  row.querySelector(".own-words textarea").value = `+strconv.Quote(words)+`;
  const mark = timers.length;
  fire("click", box);
  runTimers(mark);
  await settle(); await settle();
  const sent = posts.filter(p => p.url === "actions");
  const answered = document.querySelector("[data-inbox-panel=answered] .empty");
  process.stdout.write("\n" + JSON.stringify({result: row.querySelector(".answer-result").textContent, note: row.querySelector(".answer-note").textContent, answered: answered ? answered.textContent : "", body: sent.length ? sent[0].options.body : "", headers: sent.length ? sent[0].options.headers : {}, count: sent.length}));
`)
		var got struct {
			Result, Note, Answered, Body string
			Headers                      map[string]string
			Count                        int
		}
		if err := json.Unmarshal([]byte(out[strings.LastIndex(out, "\n")+1:]), &got); err != nil {
			t.Fatalf("the page request: %v\n%s", err, out)
		}
		if got.Count == 0 {
			return got.Result
		}
		req := httptest.NewRequest(http.MethodPost, "http://"+s.host+"/"+s.token+"/actions", strings.NewReader(got.Body))
		req.Header.Set("Origin", "http://"+s.host)
		for k, v := range got.Headers {
			req.Header.Set(k, v)
		}
		reply := httptest.NewRecorder()
		s.handler.ServeHTTP(reply, req)
		if reply.Code != http.StatusOK || got.Count != 1 || len(s.sent) != 1 || s.sent[0].Item != s.item || s.sent[0].Option != option || s.sent[0].Text != words && option != reviewApprove {
			t.Fatalf("%s: answer = %d %s, posts %d, sent %+v", option, reply.Code, reply.Body.String(), got.Count, s.sent)
		}
		// Answered lists questions only, so a sent review says where it goes.
		if got.Note != "The review leaves the Inbox at the next update." {
			t.Errorf("%s: the sent review says %q", option, got.Note)
		}
		// Review finding: after a review answer, the empty Answered panel said
		// "No answers yet", as if the answer was lost. It names questions
		// only and says where an answered review goes.
		if want := "No answered questions in the last 12 hours.Your answers to questions show up here. A review that you answer leaves the Inbox."; got.Answered != want {
			t.Errorf("%s: the empty Answered panel says %q, want %q", option, got.Answered, want)
		}
		return ""
	}
	press(t, reviewApprove, "")
	// Approve sends no words, so typed words stop it with a message instead
	// of being dropped.
	if said := press(t, reviewApprove, "Looks fine, ship it."); said != "Clear your words, or choose Request changes." {
		t.Errorf("Approve with typed words posted, or said %q", said)
	}
	if said := press(t, reviewRequestChanges, ""); !strings.Contains(said, "Write what to change") {
		t.Errorf("Request changes with no words posted, or said %q", said)
	}
	press(t, reviewRequestChanges, "Add a test for the empty list.")

	// The Approve warning goes once Request changes makes the answer valid,
	// and a review answered elsewhere offers no terminal answer.
	s := newServedInboxWith(t, ask)
	runServedPage(t, s.page(t), `
  const row = document.querySelectorAll("[data-question]").find(n => n.dataset.question === "`+s.item+`");
  const box = label => row.querySelectorAll("[data-option]").find(n => n.dataset.option === label);
  const line = row.querySelector(".answer-result");
  row.querySelector(".own-words textarea").value = "Add a test for the empty list.";
  fire("click", box(`+strconv.Quote(reviewApprove)+`));
  assert.strictEqual(line.textContent, "Clear your words, or choose Request changes.");
  const mark = timers.length;
  respond = () => ({status: 409, body: {reason: "question is no longer open", outcome: "closed"}});
  fire("click", box(`+strconv.Quote(reviewRequestChanges)+`));
  assert.ok(line.textContent === "" && !line.classList.contains("answer-error"), "the warning stayed after Request changes: " + line.textContent);
  runTimers(mark);
  await settle(); await settle();
  assert.strictEqual(posts.filter(p => p.url === "actions").length, 1, "Request changes did not post once");
  assert.strictEqual(line.textContent, "Not sent: it was already answered or closed.");
  const note = row.querySelector(".answer-note").textContent;
  assert.ok(!note.includes("terminal"), "a closed review says to answer in the terminal: " + note);
  // Review finding: the closed card said "Update the board.", but the page
  // has no such control and its automatic update waits while the box has
  // words.
  assert.strictEqual(note, "Reload the page.");
  assert.strictEqual(row.querySelector(".card-copy").hidden, true, "a closed review shows its copy buttons");
`)
}

// domModelJS is a small DOM for page-script tests. It parses served HTML,
// matches the selectors the page scripts use, and keeps the browser's split
// of current and default form state. The harness defines vm.
const domModelJS = `const voids = ["area","base","br","col","embed","hr","img","input","link","meta","source","track","wbr"];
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
  remove() { if (this.parentNode) { this.parentNode.nodes = this.parentNode.nodes.filter(n => n !== this); this.parentNode = null; } }
  replaceChildren() { this.nodes = []; }
  append(...items) { items.forEach(item => item instanceof Node ? this.appendChild(item) : this.nodes.push(String(item))); }
  select() { this.textSelected = true; }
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
// fire sends an event from target up through its parents.
function fire(name, target) { let stopped = false; for (let n = target; n; n = n.parentNode) (n.listeners[name] || []).forEach(fn => fn.call(n, {type: name, target, preventDefault(){}, stopPropagation(){}})); }
// loadPage runs the page script on document as a browser does: while the
// page is loading, then DOMContentLoaded.
function loadPage(source, context) {
  context.document.readyState = "loading";
  vm.runInNewContext(source, context);
  context.document.readyState = "interactive";
  (context.document.listeners.DOMContentLoaded || []).forEach(fn => fn.call(context.document, {type: "DOMContentLoaded"}));
}
`
