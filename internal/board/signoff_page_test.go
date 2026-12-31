package board

import (
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

// A one-way door starts with no option chosen, and its answer goes through
// the passkey: the bar button starts no hold on the page and makes no
// ordinary answer request. This browser has no passkey support, so nothing
// is sent, and the card says so in one notice.
func TestOneWayAnswerUsesSignoffWithoutClientHold(t *testing.T) {
	s := newServedInboxWith(t, oneWayAsk(t))
	runServedPage(t, s.page(t), answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`), to = row.dataset.answerTo;
  assert.strictEqual(row.dataset.oneWay, "true");
  const send = row.querySelector("[data-answer]"), go = pick(row, "Go");
  // The recommended option does not start chosen on a one-way door.
  assert.ok(row.querySelectorAll("[data-option], [data-own-words]").every(n => !n.checked && !n.disabled), "a one-way door starts with an answer chosen");
  assert.ok(send.disabled && send.textContent === "Choose an answer", "the bar can send with nothing chosen: " + send.textContent);
  // The door sentence stands above the options, and the bar names the passkey
  // before the choice.
  const door = row.querySelector(".door-stake");
  assert.ok(door && shown(door) && door.textContent.includes("One-way door.") && door.textContent.includes("This cannot be undone."), "the card has no door sentence");
  assert.strictEqual(row.querySelectorAll(".door-stake, [data-option]")[0], door, "the door sentence is below the options");
  assert.strictEqual(row.querySelector("[data-answer-say]").textContent, "Then the board asks for your passkey and sends it to " + to + " at once.");
  choose(go);
  assert.ok(!send.disabled && send.textContent === "Confirm A with your passkey", send.textContent);
  assert.strictEqual(row.querySelector("[data-answer-say]").textContent, "Sends Go to " + to + " at once. There is no undo.");
  const mark = timers.length;
  fire("click", send);
  assert.ok(row.dataset.delivery !== "holding" && !row.querySelector(".answer-hold"), "a one-way answer waits in the undo hold");
  runTimers(mark);
  await settle(); await settle();
  assert.strictEqual(posts.filter(p => p.url === "actions" || p.url === "signoff/answer").length, 0, "an answer left a browser that cannot sign");
  // Review finding: a board that could not sign hid the terminal answer.
  assert.strictEqual(row.dataset.delivery, "refused");
  assert.strictEqual(row.querySelector(".answer-state-title").textContent, "Not sent");
  assert.strictEqual(row.querySelector("[data-answer-state] .answer-result").textContent, "This browser has no passkey support. Open the page in Safari or Chrome, or answer in the terminal. Nothing reached " + to + ".");
  const copy = row.querySelector("[data-answer-copy]");
  assert.ok(shown(copy) && copy.textContent === "Copy the command for answer A" && copy.dataset.command, "the refused one-way answer has no terminal answer");
`)
}

// oneWayAsk is a one-way question with the options Go (recommended) and Not
// yet.
func oneWayAsk(t *testing.T) Message {
	t.Helper()
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"recommended":"Go","options":[{"label":"Go"},{"label":"Not yet"}],"door":"one-way","blocking":true}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	return ask
}

// While the passkey prompt is open the card says that it waits and that
// nothing is sent yet. Cancel closes the prompt and returns to the chosen
// answer with nothing sent; a confirmed prompt sends the answer once.
func TestOneWayAnswerWaitsForThePasskeyAndCancelSendsNothing(t *testing.T) {
	s := newServedInboxWith(t, oneWayAsk(t))
	// This browser has a passkey. Its prompt stays open until the scenario
	// confirms it, and closes on the signal of the request, as a browser's does.
	const browser = `
let prompt = null;
function bytes(value) { return Uint8Array.from(Buffer.from(value)).buffer; }
window.PublicKeyCredential = function () {};
context.navigator.credentials = {get(request) { return new Promise((resolve, reject) => {
  prompt = {confirm() { resolve({rawId: bytes("cred"), response: {clientDataJSON: bytes("client"), authenticatorData: bytes("auth"), signature: bytes("signature")}}); }};
  request.signal.addEventListener("abort", () => reject(new Error("closed")));
}); }};
Object.assign(context, {AbortController, atob, btoa});
`
	runServedPageIn(t, s.page(t), browser, answerCardJS+`
  respond = url => url === "signoff/challenge" ? {status: 200, body: {nonce: "nonce", challenge: "AAAA", credential_ids: ["Y3JlZA"], rp_id: "localhost"}} : {status: 200, body: {ok: true, id: "msg-1"}};
  const row = card(`+strconv.Quote(s.item)+`), send = row.querySelector("[data-answer]"), say = row.querySelector("[data-answer-say]"), cancel = row.querySelector("[data-answer-cancel]");
  const signed = () => posts.filter(p => p.url === "signoff/answer");
  choose(pick(row, "Go"));
  assert.ok(!shown(cancel), "Cancel shows with no prompt open");
  fire("click", send);
  await settle(); await settle();
  assert.ok(prompt, "the passkey prompt did not open");
  assert.ok(row.dataset.delivery === "sending" && send.disabled && send.textContent === "Waiting for your passkey…", "the card does not say that it waits: " + send.textContent);
  assert.strictEqual(say.textContent, "Nothing is sent until you confirm.");
  assert.ok(shown(cancel) && !row.querySelector(".answer-hold"), "the waiting card has no Cancel, or has an undo clock");

  fire("click", cancel);
  await settle(); await settle();
  assert.ok(row.dataset.delivery === undefined && pick(row, "Go").checked && !pick(row, "Go").disabled, "Cancel did not return to the chosen answer");
  assert.ok(!send.disabled && send.textContent === "Confirm A with your passkey" && !shown(cancel), "the card cannot confirm again after Cancel");
  assert.strictEqual(say.textContent, "Cancelled. Nothing was sent.");
  assert.strictEqual(signed().length, 0, "a cancelled prompt sent an answer");

  prompt = null;
  fire("click", send);
  await settle(); await settle();
  prompt.confirm();
  await settle(); await settle(); await settle();
  assert.strictEqual(signed().length, 1, "the confirmed answer did not go once");
  assert.strictEqual(JSON.parse(signed()[0].options.body).option, "Go");
  assert.strictEqual(row.dataset.delivery, "sent");
`)
}

// With no passkey set up, a one-way card says so before the owner chooses:
// the notice stands in the place of the bar, with the setup command one press
// away and the terminal command of the chosen answer. Check again reads the
// passkey state from the board and gives the bar back.
func TestOneWayAnswerWithNoPasskeySaysSoBeforeTheChoice(t *testing.T) {
	s := newServedInboxWith(t, oneWayAsk(t))
	m := s.model
	var off, ready strings.Builder
	m.Passkey = &passkey.Status{State: "unregistered"}
	if err := writeLiveHTML(&off, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	m.Passkey = &passkey.Status{State: "ready"}
	if err := writeLiveHTML(&ready, m, "live-token", ""); err != nil {
		t.Fatal(err)
	}
	later, err := json.Marshal(ready.String())
	if err != nil {
		t.Fatal(err)
	}
	runServedPage(t, off.String(), answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`), bar = row.querySelector("[data-answer-bar]"), notice = row.querySelector("[data-answer-state]");
  const add = notice.querySelector("[data-passkey-setup]"), copy = notice.querySelector("[data-answer-copy]");
  assert.ok(!shown(bar) && shown(notice), "the card with no passkey shows the send bar");
  assert.strictEqual(notice.querySelector(".answer-state-title").textContent, "This answer needs a passkey. No passkey is set up here.");
  assert.strictEqual(notice.querySelector(".answer-result").textContent, "Run amq-board passkey add once in a terminal, or answer from a terminal.");
  assert.ok(shown(add) && add.textContent === "Copy the setup command" && add.dataset.command === "amq-board passkey add", "the setup command is not one press away");
  assert.ok(shown(copy) && copy.disabled && copy.textContent === "Choose an answer to copy its command", "the answer copy button does not say what it waits for");
  assert.ok(!shown(row.querySelector("[data-door-step]")), "the door sentence promises a passkey step");
  choose(pick(row, "Go"));
  assert.ok(!copy.disabled && copy.textContent === "Copy the command for answer A" && copy.dataset.command, "the chosen answer has no terminal command");
  assert.strictEqual(posts.length, 0, "the card sent a request");

  // The owner ran the setup command.
  context.DOMParser = function () { this.parseFromString = source => parse(source); };
  context.fetch = async () => ({ok: true, status: 200, text: async () => `+string(later)+`});
  fire("click", row.querySelector("[data-passkey-check]"));
  for (let i = 0; i < 6; i++) await settle();
  const send = row.querySelector("[data-answer]");
  assert.ok(shown(bar) && !shown(notice) && pick(row, "Go").checked, "Check again did not give the bar back");
  assert.ok(!send.disabled && send.textContent === "Confirm A with your passkey", send.textContent);
`)
}

// Review finding: a one-way question that changed after the page drew it
// kept Try again, which could never work. The passkey challenge refuses it
// with the outcome "changed", and the card says "The question changed.
// Reload the page." with no Try again and no command for the old answer.
func TestOneWayAnswerToAChangedQuestionOffersNoSecondTry(t *testing.T) {
	s := newServedInboxWith(t, oneWayAsk(t))
	// This browser has a passkey; the board refuses the challenge.
	const browser = `
window.PublicKeyCredential = function () {};
context.navigator.credentials = {get() { throw new Error("the prompt opened for a refused challenge"); }};
`
	runServedPageIn(t, s.page(t), browser, answerCardJS+`
  respond = () => ({status: 409, body: {reason: "the question changed after it was displayed; reload the page", outcome: "changed"}});
  const row = card(`+strconv.Quote(s.item)+`);
  choose(pick(row, "Go"));
  fire("click", row.querySelector("[data-answer]"));
  await settle(); await settle();
  assert.deepStrictEqual(posts.map(p => p.url), ["signoff/challenge"]);
  assert.strictEqual(row.dataset.delivery, "refused");
  assert.strictEqual(row.querySelector(".answer-state-title").textContent, "Not sent");
  assert.strictEqual(row.querySelector("[data-answer-state] .answer-result").textContent, "The question changed. Reload the page.");
  assert.ok(!shown(row.querySelector("[data-answer-retry]")) && !shown(row.querySelector("[data-answer-copy]")), "a changed question offers the old answer again");
`)
}

// Maintainer #2549 11:26 UTC; agent-message-queue-e4lw.1: a live refresh must keep the active passkey row through the prompt and release it on completion.
func TestSignoffPageSendsOnceAndSurvivesRefresh(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	page := assetText(t, "page.js")
	preserveAt := strings.Index(page, "amqSignoffPreserveRows(view, nextView)")
	if preserveAt < 0 || strings.Index(page, "view.replaceWith(nextView)") < preserveAt {
		t.Fatal("a live update does not keep the active signoff rows")
	}
	harness := `const assert = require("assert");
` + assetText(t, "signoff.js") + `
function bytes(value) { return Uint8Array.from(Buffer.from(value)).buffer; }
var row = {id: "item", closest() { return {dataset: {writeToken: "token"}}; }};
function fixture(answer) {
  var f = {posts: [], reports: [], sign: null};
  f.flow = amqSignoffFlow({
    fetch: async function (path, options) {
      f.posts.push({path: path, body: JSON.parse(options.body), keepalive: options.keepalive});
      if (path === "signoff/answer") { return answer(); }
      return {ok: true, json: async function () { return {nonce: "nonce", challenge: "AAAA", credential_ids: ["Y3JlZA"], rp_id: "localhost"}; }};
    },
    credentials: {get: function (request) {
      assert.strictEqual(request.publicKey.userVerification, "required");
      return new Promise(function (resolve) { f.sign = function () {
        resolve({rawId: bytes("cred"), response: {clientDataJSON: bytes("client"), authenticatorData: bytes("auth"), signature: bytes("signature")}});
      }; });
    }}
  });
  f.start = function (payload) { return f.flow(row, payload, function (message) { f.reports.push(message); }); };
  return f;
}
async function flush() { for (var index = 0; index < 12; index++) { await Promise.resolve(); } }
function refresh() {
  var replacement = {id: "item", replaceWith(node) { this.preserved = node; }};
  amqSignoffPreserveRows({querySelectorAll() { return [row]; }}, {querySelectorAll() { return [replacement]; }});
  return replacement.preserved;
}
(async function () {
  var sent = fixture(async function () { return {ok: true, json: async function () { return {id: "receipt"}; }}; });
  var pending = sent.start({action: "answer", item: "item", text: "Ship it", expect: "sha256:dialog"});
  await flush();
  assert.deepStrictEqual(sent.posts.map(function (post) { return post.path; }), ["signoff/challenge"]);
  assert.strictEqual(refresh(), row, "a live update during the prompt detached the row");
  sent.sign();
  var signed = await pending;
  assert.strictEqual(signed.reply.id, "receipt");
  assert.strictEqual(sent.posts.length, 2);
  assert.deepStrictEqual(sent.posts[1], {path: "signoff/answer", keepalive: true, body: {action: "answer", item: "item", text: "Ship it", expect: "sha256:dialog",
    nonce: "nonce", credential_id: "Y3JlZA", client_data_json: "Y2xpZW50", authenticator_data: "YXV0aA", signature: "c2lnbmF0dXJl"}});
  assert.strictEqual(sent.reports[sent.reports.length - 1], "Sending…");
  assert.strictEqual(refresh(), undefined, "a finished row still blocks the live update");

  // A lost network after the POST is an unknown result, not "Not sent". A body
  // over the browser's keepalive limit goes without keepalive.
  var lost = fixture(async function () { throw new TypeError("network lost"); });
  pending = lost.start({action: "answer", item: "item", text: "a".repeat(64 * 1024)});
  await flush();
  lost.sign();
  assert.deepStrictEqual(await pending, {response: null, reply: null});
  assert.strictEqual(lost.posts[1].keepalive, false);
  // The page shows the terminal answer when the board can sign nothing.
  var unavailable = [];
  var refused = amqSignoffFlow({credentials: {get() {}}, fetch: async function () { return {ok: false, status: 403, json: async function () { return {reason: "no passkey"}; }}; }});
  assert.strictEqual(await refused(row, {action: "answer"}, function (message, error, flag, outcome) { unavailable.push(message, error, flag, outcome); }), null);
  assert.deepStrictEqual(unavailable, ["Not sent: no passkey.", true, true, undefined]);
  assert(!lost.reports.some(function (message) { return message.includes("Not sent"); }), lost.reports.join("|"));
})().catch(function (err) { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("signoff page: %v\n%s", err, output)
	}
}
