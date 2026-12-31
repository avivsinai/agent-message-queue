package board

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

func TestAnswerHoldReachesPage(t *testing.T) {
	var out strings.Builder
	if err := WriteHTML(&out, Model{Config: DefaultConfig()}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `data-answer-hold-ms="15000"`) {
		t.Fatal("page does not carry the 15 s answer hold")
	}
	if !strings.Contains(pageJS, "holdThenSend") || !strings.Contains(pageCSS, ".answer-hold") {
		t.Fatal("keyboard assets are not wired into the page")
	}
	pane, err := PaneJSON(Model{Config: DefaultConfig()})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pane), `"answer_hold_ms":15000`) {
		t.Fatalf("effective answer hold missing from pane: %s", pane)
	}
}

func TestInboxKeyboardGuardsReachLiveMarkup(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow)
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Go","effect":"allow"},{"label":"Deny deploy","effect":"deny"},{"label":"Deny.","effect":"deny"},{"label":"Denylist","effect":"allow"},{"label":"Keep blocked","effect":"deny"},{"label":"Uppercase","effect":"ALLOW"}],"recommended":"Deny deploy","door":"one-way","blocking":true}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	var page strings.Builder
	if err := writeLiveHTML(&page, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`data-door="one-way"`,
		// Each option is a radio input that carries its effect: only an
		// exact "allow" lets a hold send when the owner leaves the page.
		`<input type="radio" name="answer-`,
		`data-option="Go" data-letter="A" data-effect="allow"`,
		`data-option="Deny deploy" data-letter="B" data-effect="deny"`,
		`data-option="Deny." data-letter="C" data-effect="deny"`,
		`data-option="Denylist" data-letter="D" data-effect="allow"`,
		`data-option="Keep blocked" data-letter="E" data-effect="deny"`,
		`data-option="Uppercase" data-letter="F" data-effect=""`,
	} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("live Inbox markup lacks %s", want)
		}
	}
	// A one-way door starts with no option chosen, the recommended one too.
	if strings.Contains(withoutEmbeddedAssets(page.String()), " checked") {
		t.Error("an option of a one-way door starts chosen")
	}
	var staticPage strings.Builder
	if err := WriteHTML(&staticPage, m, ""); err != nil {
		t.Fatal(err)
	}
	// The row is the Tab stop of an item. The item itself takes focus only
	// from the page's keys, and a page that cannot answer has none.
	focusable := regexp.MustCompile(`<article class="owner-item"[^>]* tabindex="-1"`)
	if !focusable.MatchString(page.String()) {
		t.Error("the live Inbox item cannot take focus from the keys")
	}
	if focusable.MatchString(staticPage.String()) || strings.Contains(staticPage.String(), `tabindex="0"`) {
		t.Error("read-only Inbox cards add dead Tab stops")
	}
}

func publishedPermissionQuestion(t *testing.T) format.Message {
	t.Helper()
	home := t.TempDir()
	identity, err := fsq.SnapshotDeliveryRoot(home)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(home, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	payload, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "cwd": "/work/keyboard",
		"tool_input": map[string]any{"command": "go test ./..."},
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := permlearn.ParseAtRoot(payload, requestNow, "/work/keyboard")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := permlearn.RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	if err := permlearn.Publish(root, "native", event, requestNow, filepath.Join(home, "settings.json")); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root.Base(), "agents", "user", "inbox", "new", "*.md"))
	if err != nil || len(files) != 1 {
		t.Fatalf("published questions = %v, %v", files, err)
	}
	published, err := format.ReadMessageFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return published
}

// The card keys choose and move; no key sends an answer. 1-9 choose an
// option, e chooses "Answer in your own words" and goes to its text box,
// Enter on the card goes to the bar button, z and Escape undo a hold. A hold
// that the owner leaves is sent with keepalive only for an allow answer;
// every other answer is cancelled. An out-of-date page sends nothing.
func TestInboxKeyboardAnswerFlow(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"recommended":"Go","options":[{"label":"Go","effect":"allow"},{"label":"Deny deploy","effect":"deny"},{"label":"Later"}]}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	s := newServedInboxWith(t, ask)
	html := s.page(t)
	runServedPage(t, html, answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`), send = row.querySelector("[data-answer]"), say = row.querySelector("[data-answer-say]");
  const ended = [];
  window.dispatchEvent = event => ended.push(event.type);
  context.Event = function (type) { this.type = type; };
  const key = (name, target) => fire("keydown", target || row, {key: name});
  row.focus();
  // A digit chooses; a digit with no option changes nothing.
  key("2");
  assert.ok(pick(row, "Deny deploy").checked && send.textContent === "Send answer B", "2 did not choose the second option");
  key("9");
  assert.ok(pick(row, "Deny deploy").checked, "a digit with no option changed the choice");
  // A key with Meta, Alt or Ctrl belongs to the browser: the card takes none.
  for (const held of ["metaKey", "altKey", "ctrlKey"]) {
    let taken = false;
    fire("keydown", row, {key: "1", [held]: true, preventDefault() { taken = true; }});
    assert.ok(pick(row, "Deny deploy").checked && !taken, "a digit with " + held + " chose an option or took the browser's key");
  }
  // Enter on the card goes to the bar button. It sends nothing.
  const mark = timers.length;
  key("Enter");
  runTimers(mark);
  await settle();
  assert.ok(document.activeElement === send && answers().length === 0 && row.dataset.delivery === undefined, "Enter on the card started an answer");
  // The move keys leave the focus on the item's row line: Enter there does the same.
  const line = row.querySelector(".item-open > summary");
  let closed = true;
  line.focus();
  fire("keydown", line, {key: "Enter", preventDefault() { closed = false; }});
  assert.ok(document.activeElement === send && !closed && answers().length === 0, "Enter on the open item's row line did not go to the send button");
  // e chooses the owner's own words and goes to the text box; keys typed
  // there are text.
  key("e");
  const own = row.querySelector("[data-own-words]"), field = own.closest(".option").querySelector("textarea");
  assert.ok(own.checked && document.activeElement === field, "e did not go to the text box");
  assert.ok(send.disabled && say.textContent === "Write your answer first.", "the bar can send empty words: " + say.textContent);
  key("1", field);
  assert.ok(own.checked, "a digit typed in the text box chose an option");
  key("1");
  assert.ok(pick(row, "Go").checked && !send.disabled, "1 did not choose the first option");

  // z and Escape undo a hold; the keys change nothing while the clock runs.
  for (const undo of ["z", "Escape"]) {
    const held = timers.length;
    fire("click", send);
    assert.strictEqual(row.dataset.delivery, "holding");
    key("2"); key("Enter");
    assert.ok(pick(row, "Go").checked, "a digit changed the held answer");
    key(undo);
    runTimers(held);
    await settle();
    assert.ok(answers().length === 0 && row.dataset.delivery === undefined && !row.querySelector(".answer-hold"), undo + " did not stop the answer");
    assert.strictEqual(say.textContent, "Stopped. Nothing was sent.");
  }
  assert.deepStrictEqual(ended, ["amq-hold-end", "amq-hold-end"], "the page was not told that the hold ended");

  // The page goes out of date while the clock runs: nothing is sent. The
  // notice offers the update in the place of Try again, and Try again sends
  // nothing from the old page.
  const late = timers.length;
  fire("click", send);
  now += 60 * 60 * 1000;
  runTimers(late);
  await settle(); await settle();
  assert.strictEqual(row.dataset.delivery, "refused");
  assert.ok(row.querySelector("[data-answer-state] .answer-result").textContent.startsWith("The page was out of date. Update the page, then try again. Nothing reached "));
  const retry = row.querySelector("[data-answer-retry]");
  assert.ok(!shown(retry) && shown(row.querySelector("[data-answer-state] [data-answer-update]")), "an out-of-date page offers Try again before the update");
  fire("click", retry);
  await settle(); await settle();
  assert.strictEqual(answers().length, 0, "an out-of-date page sent an answer");
  // The old page keeps the choice open, so the owner loses no words; only
  // its send is off.
  key("2");
  assert.ok(pick(row, "Deny deploy").checked && row.dataset.delivery === undefined, "an out-of-date page took no new choice");
  assert.ok(send.disabled && shown(row.querySelector("[data-answer-bar] [data-answer-update]")), "an out-of-date page can send");
  assert.strictEqual(say.textContent, "This page is out of date. Update it, then answer. Your choice and your words stay.");
  const old = timers.length;
  fire("click", send);
  runTimers(old);
  await settle(); await settle();
  assert.strictEqual(answers().length, 0, "an out-of-date page sent an answer");
`)

	// The owner leaves the page while the clock runs.
	for _, leave := range []struct {
		option string
		sends  bool
	}{{"Go", true}, {"Deny deploy", false}, {"Later", false}} {
		runServedPage(t, html, answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`), sends = `+strconv.FormatBool(leave.sends)+`;
  choose(pick(row, `+strconv.Quote(leave.option)+`));
  const mark = timers.length;
  fire("click", row.querySelector("[data-answer]"));
  assert.strictEqual(row.dataset.delivery, "holding");
  (windowListeners.pagehide || []).forEach(fn => fn({type: "pagehide"}));
  await settle(); await settle();
  runTimers(mark);
  await settle();
  const sent = answers();
  assert.strictEqual(sent.length, sends ? 1 : 0, `+strconv.Quote(leave.option)+` + ": posts after the page hid = " + sent.length);
  if (sends) assert.strictEqual(sent[0].options.keepalive, true, "the answer of a hidden page went without keepalive");
  else assert.strictEqual(row.dataset.delivery, undefined, "a cancelled hold left a state on the card");
`)
	}

	// A permission question keeps its own action: the recommended "Keep
	// blocked" starts chosen, and the bar button sends it after the hold.
	published := publishedPermissionQuestion(t)
	learn := requestMessage(published.Header.ID, published.Header.Kind, published.Header.Thread, published.Header.From, published.Header.To, "", requestNow)
	learn.Subject, learn.Body, learn.Context, learn.Labels = published.Header.Subject, published.Body, published.Header.Context, published.Header.Labels
	p := newServedInboxWith(t, learn)
	runServedPage(t, p.page(t), answerCardJS+`
  const row = card(`+strconv.Quote(p.item)+`);
  assert.strictEqual(row.dataset.permlearn, "true");
  assert.ok(pick(row, "Keep blocked").checked, "the recommended Keep blocked does not start chosen");
  assert.strictEqual(row.querySelector("[data-own-words]"), null, "a permission question takes free words");
  const mark = timers.length;
  fire("click", row.querySelector("[data-answer]"));
  assert.ok(row.dataset.delivery === "holding" && answers().length === 0, "Keep blocked did not wait in the undo hold");
  runTimers(mark);
  await settle(); await settle();
  assert.strictEqual(answers().length, 1, "Keep blocked did not post once");
  const body = JSON.parse(answers()[0].options.body);
  assert.deepStrictEqual({action: body.action, option: body.option}, {action: "permlearn.block", option: "Keep blocked"}, "Keep blocked used the generic answer action");
`)
}

// Review finding on the answer card: a card that the owner left open with
// typed words went out of date after 30 minutes, said "Reload it", and the
// reload lost the choice and the words. The card now offers Update, which runs
// the page's live update: the choice and the words stay, and the send is off
// until the page is current.
func TestOutOfDateAnswerCardUpdatesAndKeepsTheAnswer(t *testing.T) {
	s := newServedInbox(t)
	m := s.model
	var first, next strings.Builder
	if err := writeLiveHTML(&first, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	old, err := PaneJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	// The board checked again 40 minutes later, and nothing else changed.
	m.ConfirmedAt = requestNow.Add(40 * time.Minute)
	if err := writeLiveHTML(&next, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	current, err := PaneJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	page, err := json.Marshal(next.String())
	if err != nil {
		t.Fatal(err)
	}
	runServedPage(t, first.String(), answerCardJS+`
  const sent = [];
  let checked = false;
  context.DOMParser = function () { this.parseFromString = source => parse(source); };
  context.fetch = async (url, options) => {
    if (url === "pane.json") return {ok: true, status: 200, json: async () => checked ? `+string(current)+` : `+string(old)+`};
    if (url === "") return {ok: true, status: 200, text: async () => `+string(page)+`};
    sent.push(JSON.parse(options.body));
    return {ok: true, status: 200, json: async () => ({ok: true, id: "msg-1"})};
  };
  const row = () => card(`+strconv.Quote(s.item)+`), bar = () => row().querySelector("[data-answer]");
  const own = () => row().querySelector("[data-own-words]"), words = () => own().closest(".option").querySelector("textarea");
  const say = () => row().querySelector("[data-answer-say]").textContent, update = () => row().querySelector("[data-answer-bar] [data-answer-update]");
  async function pressUpdate() { fire("click", update()); for (let i = 0; i < 10; i++) await settle(); }
  choose(own());
  words().value = "Not before the release.";
  fire("input", words());
  assert.ok(!bar().disabled && bar().textContent === "Send your answer" && !shown(update()), "the current card cannot send");

  // A press on the old page sends nothing: the bar says why and offers Update.
  now += 40 * 60 * 1000;
  fire("click", bar());
  assert.ok(bar().disabled && shown(update()) && !words().disabled, "the old card can send, has no Update, or locked the words");
  assert.strictEqual(say(), "This page is out of date. Update it, then answer. Your choice and your words stay.");

  // The board has no newer page: the card says so and stays as it is.
  await pressUpdate();
  assert.strictEqual(say(), "The update did not bring a newer page, so this page is still out of date. Your choice and your words stay.");
  assert.ok(bar().disabled && shown(update()) && !update().disabled, "the card cannot try the update again");

  // The board has a newer page: the card is current, with the same answer.
  checked = true;
  const before = row();
  await pressUpdate();
  assert.ok(row() !== before, "Update did not bring the newer page");
  assert.ok(own().checked && words().value === "Not before the release.", "Update lost the choice or the typed words");
  assert.ok(!bar().disabled && bar().textContent === "Send your answer" && !shown(update()), "the updated card cannot send: " + say());
  assert.strictEqual(sent.length, 0, "an answer went out before the owner sent it");
  await press(row());
  assert.deepStrictEqual(sent, [{action: "answer", item: `+strconv.Quote(s.item)+`, text: "Not before the release."}]);
`)
}

// A live update replaces every card. The answer card keeps what the owner
// did: the chosen option, a typed text, the running clock, a running send
// and the shown result. No update opens a second send after a sent, a closed
// or an uncertain answer; only a refused answer keeps Try again.
func TestLiveUpdateKeepsTheAnswerCard(t *testing.T) {
	s := newServedInbox(t)
	m := s.model
	var first strings.Builder
	if err := writeLiveHTML(&first, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	var pages, panes []string
	for range 4 {
		m.Generation++
		var page strings.Builder
		if err := writeLiveHTML(&page, m, "live-token", ""); err != nil {
			t.Fatal(err)
		}
		pane, err := PaneJSON(m)
		if err != nil {
			t.Fatal(err)
		}
		pages, panes = append(pages, page.String()), append(panes, string(pane))
	}
	next, err := json.Marshal(pages)
	if err != nil {
		t.Fatal(err)
	}
	prelude := answerCardJS + `
  const pages = ` + string(next) + `, panes = [` + strings.Join(panes, ",") + `];
  let step = 0, answer = null;
  const sent = [];
  context.DOMParser = function () { this.parseFromString = source => parse(source); };
  context.fetch = (url, options) => {
    if (url === "pane.json") return Promise.resolve({ok: true, status: 200, json: async () => panes[step]});
    if (url === "") return Promise.resolve({ok: true, status: 200, text: async () => pages[step]});
    sent.push(JSON.parse(options.body));
    return new Promise(resolve => { answer = (status, body) => resolve({ok: status < 300, status, json: async () => body}); });
  };
  const row = () => card(` + strconv.Quote(s.item) + `);
  const bar = () => row().querySelector("[data-answer]");
  const words = () => row().querySelector("[data-own-words]").closest(".option").querySelector("textarea");
  // update is a press on the page's own Try again. It says if the card was replaced.
  async function update() {
    const before = row();
    fire("click", document.querySelector("#live-fail [data-retry]"));
    for (let i = 0; i < 10; i++) await settle();
    if (row() === before) return false;
    step++;
    return true;
  }
  async function reply(status, body) { answer(status, body); await settle(); await settle(); }
`
	sending := prelude + `
  // The owner chooses another option than the recommended one, and writes words.
  choose(pick(row(), "Small fix"));
  words().value = "Not before the release.";
  fire("input", words());
  assert.ok(await update(), "the update did not replace the card");
  assert.ok(pick(row(), "Small fix").checked && !pick(row(), "Full rewrite").checked, "the update lost the chosen option");
  assert.strictEqual(words().value, "Not before the release.", "the update lost the typed text");
  assert.ok(bar().textContent === "Send answer A" && !bar().disabled && sent.length === 0, "the replaced card cannot send the chosen answer");

  // The clock runs: the page keeps the card until it ends.
  const mark = timers.length;
  fire("click", bar());
  assert.ok(!(await update()), "an update replaced a card with a running clock");
  assert.ok(row().dataset.delivery === "holding" && row().querySelector(".answer-hold"), "the update lost the clock");
  runTimers(mark);
  await settle();
  assert.strictEqual(sent.length, 1, "the answer did not post once");
  assert.deepStrictEqual(sent[0], {action: "answer", item: ` + strconv.Quote(s.item) + `, option: "Small fix"});

  // The send runs: an update replaces the card, and the new card still waits.
  assert.ok(await update(), "the update did not replace the sending card");
  assert.ok(row().dataset.delivery === "sending" && bar().disabled && bar().textContent === "Sending…", "the replaced card lost its sending state");
  assert.ok(pick(row(), "Small fix").checked && pick(row(), "Small fix").disabled, "the replaced card lost the sent choice, or opened it");
  await press(row());
  assert.strictEqual(sent.length, 1, "a second answer was posted during the send");
`
	const none = `
  await press(row());
  fire("click", row().querySelector("[data-answer-retry]"));
  fire("keydown", row(), {key: "Enter"});
  await settle(); await settle();
  assert.strictEqual(sent.length, 1, "an answer went out a second time");
`
	for _, outcome := range []struct{ name, script string }{
		{"sent", `
  await reply(200, {ok: true, id: "msg-1", recipient: "lead"});
  for (const when of ["the reply", "the next update"]) {
    assert.strictEqual(row().dataset.delivery, "sent", "after " + when);
    assert.ok(row().classList.contains("is-folded") && !row().querySelector("[data-answer-receipt]").hidden, "the sent card is not folded after " + when);
    assert.ok(row().querySelector(".answer-receipt-line").textContent.startsWith("You answered A · Small fix at "), "the receipt is lost after " + when);
    if (when === "the reply") assert.ok(await update(), "the update did not replace the sent card");
  }` + none},
		{"not confirmed", `
  await reply(502, {indeterminate: true, check_thread: "amq thread --id p2p/lead__user"});
  for (const when of ["the reply", "the next update"]) {
    assert.strictEqual(row().dataset.delivery, "unconfirmed", "after " + when);
    assert.strictEqual(row().querySelector(".answer-state-title").textContent, "Not confirmed", "after " + when);
    const thread = row().querySelector(".check-thread button");
    assert.ok(shown(thread) && thread.dataset.command === "amq thread --id p2p/lead__user", "the thread command is lost after " + when);
    assert.ok(!shown(row().querySelector("[data-answer-retry]")) && !shown(bar()), "a second send is offered after " + when);
    if (when === "the reply") assert.ok(await update(), "the update did not replace the unconfirmed card");
  }` + none},
		{"answered in another place", `
  await reply(409, {reason: "question is no longer open", outcome: "closed"});
  for (const when of ["the reply", "the next update"]) {
    assert.strictEqual(row().dataset.delivery, "closed", "after " + when);
    assert.strictEqual(row().querySelector(".answer-receipt-line").textContent, "Answered or closed in another place. Nothing was sent from this page.", "after " + when);
    const show = row().querySelector("[data-answer-receipt] [data-retry]");
    assert.ok(!show.hidden && show.textContent === "Show the answer", "the closed card has no way to the answer after " + when);
    if (when === "the reply") assert.ok(await update(), "the update did not replace the closed card");
  }` + none},
		// Review finding: a question that changed on the server kept Try again,
		// which could never work. The server names that refusal, and the card
		// says what to do, with no way to send the old answer again.
		{"question changed", `
  await reply(409, {reason: "answer does not match the current options", outcome: "changed"});
  for (const when of ["the reply", "the next update"]) {
    assert.strictEqual(row().dataset.delivery, "refused", "after " + when);
    assert.strictEqual(row().querySelector(".answer-state-title").textContent, "Not sent", "after " + when);
    assert.strictEqual(row().querySelector("[data-answer-state] .answer-result").textContent, "The question changed. Reload the page.", "after " + when);
    assert.ok(!shown(row().querySelector("[data-answer-retry]")) && !shown(row().querySelector("[data-answer-copy]")), "a changed question offers the old answer again after " + when);
    if (when === "the reply") assert.ok(await update(), "the update did not replace the card");
  }
  fire("click", row().querySelector("[data-answer-retry]"));
  await settle(); await settle();
  assert.strictEqual(sent.length, 1, "the old answer went out again");`},
		{"not sent", `
  await reply(409, {reason: "owner mailbox route changed"});
  for (const when of ["the reply", "the next update"]) {
    assert.strictEqual(row().dataset.delivery, "refused", "after " + when);
    assert.ok(row().querySelector("[data-answer-state] .answer-result").textContent.startsWith("Owner mailbox route changed. Nothing reached "), "the reason is lost after " + when);
    assert.ok(shown(row().querySelector("[data-answer-retry]")) && shown(row().querySelector("[data-answer-copy]")), "Try again or the copy button is lost after " + when);
    assert.ok(pick(row(), "Small fix").checked && !pick(row(), "Small fix").disabled, "the refused choice is lost or locked after " + when);
    if (when === "the reply") assert.ok(await update(), "the update did not replace the refused card");
  }
  // Try again on the replaced card sends the refused answer once.
  fire("click", row().querySelector("[data-answer-retry]"));
  await settle();
  assert.strictEqual(sent.length, 2, "Try again did not send");
  assert.deepStrictEqual(sent[1], sent[0], "Try again sent another answer");
  await reply(200, {ok: true, id: "msg-1", recipient: "lead"});
  assert.strictEqual(row().dataset.delivery, "sent");`},
	} {
		t.Run(outcome.name, func(t *testing.T) { runServedPage(t, first.String(), sending+outcome.script) })
	}

	// Review finding: a press on the option that is already chosen is a choice
	// too. The browser fires no change for it, so the page kept nothing, and an
	// update that moved the recommendation moved the owner's answer.
	t.Run("pressed default", func(t *testing.T) {
		moved := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
		moved.Body = "The login page fails on Safari. Which scope?"
		if err := json.Unmarshal([]byte(`{"decision":{"recommended":"Small fix","options":[{"label":"Small fix"},{"label":"Full rewrite"}]}}`), &moved.Context); err != nil {
			t.Fatal(err)
		}
		next := requestSnapshot(moved).Project(DefaultConfig(), requestNow, "test")
		next.Generation, next.GeneratedAt, next.PublishedAt = s.model.Generation+1, requestNow, requestNow
		var page strings.Builder
		if err := writeLiveHTML(&page, next, "live-token", ""); err != nil {
			t.Fatal(err)
		}
		pane, err := PaneJSON(next)
		if err != nil {
			t.Fatal(err)
		}
		runServedPage(t, first.String(), prelude+`
  pages[0] = `+strconv.Quote(page.String())+`; panes[0] = `+string(pane)+`;
  fire("click", pick(row(), "Full rewrite"));
  assert.ok(await update(), "the update did not replace the card");
  assert.ok(row().textContent.includes("Small fix") && pick(row(), "Full rewrite").checked && !pick(row(), "Small fix").checked, "the update moved the answer that the owner pressed");
  assert.strictEqual(bar().textContent, "Send answer B");
`)
	})

	// "Tell ... you saw it" sends a status and leaves the question open. An
	// update does not offer it a second time.
	t.Run("told", func(t *testing.T) {
		runServedPage(t, first.String(), prelude+`
  const mark = timers.length;
  fire("click", row().querySelector("[data-acknowledge]"));
  assert.ok(row().dataset.delivery === "holding" && row().querySelector(".answer-hold-title").textContent.startsWith("Telling "), "the status did not wait in the undo hold");
  runTimers(mark);
  await settle();
  assert.deepStrictEqual(sent, [{action: "answer", item: `+strconv.Quote(s.item)+`, disposition: "acknowledge", text: "Acknowledged."}]);
  await reply(200, {ok: true, id: "msg-1"});
  for (const when of ["the reply", "the next update"]) {
    assert.strictEqual(row().dataset.delivery, undefined, "the question is locked after " + when);
    assert.strictEqual(row().querySelector("[data-acknowledge]"), null, "the status can go a second time after " + when);
    assert.ok(row().querySelector(".answer-ack").textContent.startsWith("You told "), "the card does not say what was told after " + when);
    assert.ok(pick(row(), "Full rewrite").checked && !pick(row(), "Small fix").disabled && !bar().disabled, "the question cannot take an answer after " + when);
    if (when === "the reply") assert.ok(await update(), "the update did not replace the card");
  }
  await press(row());
  assert.strictEqual(sent.length, 2, "the open question did not take its answer");
  assert.strictEqual(sent[1].option, "Full rewrite");
`)
	})
}

// j and k move between the cards that the Inbox shows: a card that the search
// hides is not a stop.
func TestInboxMoveKeysSkipCardsThatTheFilterHides(t *testing.T) {
	var asks []Message
	for i, subject := range []string{"Keep the old index", "Drop the old index", "Keep the printed guide"} {
		ask := requestMessage("ask-"+strconv.Itoa(i), "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Duration(3-i)*time.Hour))
		ask.Subject = subject
		asks = append(asks, ask)
	}
	m := requestSnapshot(asks...).Project(DefaultConfig(), requestNow, "test")
	m.GeneratedAt, m.PublishedAt = requestNow, requestNow
	var page strings.Builder
	if err := writeLiveHTML(&page, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	runServedPage(t, page.String(), `
  const view = document.getElementById("inbox");
  const titled = text => view.querySelectorAll("[data-question]").find(c => c.textContent.includes(text));
  const first = titled("Keep the old index"), hiddenCard = titled("Drop the old index"), last = titled("Keep the printed guide");
  const search = view.querySelector(".view-search");
  search.value = "keep"; fire("input", search);
  assert.ok(!first.hidden && hiddenCard.hidden && !last.hidden, "the search did not hide the middle card");
  first.focus();
  fire("keydown", first, {key: "j"});
  // The focus goes to the row of the item, the control that opens it.
  const focused = () => document.activeElement.closest("[data-question]");
  assert.strictEqual(focused(), last, "j stopped on a hidden card");
  fire("keydown", document.activeElement, {key: "k"});
  assert.strictEqual(focused(), first, "k stopped on a hidden card");
`)
}

// A live update draws every item again, with the first one open. The item
// that the owner opened stays the open one.
func TestLiveUpdateKeepsTheOpenItemOpen(t *testing.T) {
	var asks []Message
	for i, subject := range []string{"Keep the old index", "Keep the printed guide"} {
		ask := requestMessage("ask-"+strconv.Itoa(i), "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Duration(2-i)*time.Hour))
		ask.Subject = subject
		asks = append(asks, ask)
	}
	m := requestSnapshot(asks...).Project(DefaultConfig(), requestNow, "test")
	m.Generation, m.GeneratedAt, m.PublishedAt = 1, requestNow, requestNow
	var first, second strings.Builder
	if err := writeLiveHTML(&first, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	m.Generation++
	if err := writeLiveHTML(&second, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	pane, err := PaneJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	runServedPage(t, first.String(), `
  const next = `+strconv.Quote(second.String())+`, pane = `+string(pane)+`;
  context.DOMParser = function () { this.parseFromString = source => parse(source); };
  context.fetch = url => Promise.resolve(url === "pane.json" ? {ok: true, status: 200, json: async () => pane} : {ok: true, status: 200, text: async () => next});
  const folds = () => document.getElementById("inbox").querySelectorAll(".item-open");
  const open = () => folds().filter(fold => fold.open).map(fold => fold.querySelector(".question-title").textContent).join();
  assert.strictEqual(open(), "Keep the old index", "the first item does not start open");
  // The owner opens the second row; the browser closes the first.
  const before = folds();
  before[0].open = false; before[1].open = true;
  fire("click", document.querySelector("#live-fail [data-retry]"));
  for (let i = 0; i < 10; i++) await settle();
  assert.notStrictEqual(folds()[1], before[1], "the update did not replace the items");
  assert.strictEqual(open(), "Keep the printed guide", "the update moved the open item");
`)
}
