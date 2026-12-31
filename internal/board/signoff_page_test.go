package board

import (
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A one-way door starts with no option chosen, and its answer goes through
// the passkey: the bar button starts no hold on the page and makes no
// ordinary answer request. This browser has no passkey support, so nothing
// is sent, and the card says so in one notice.
func TestOneWayAnswerUsesSignoffWithoutClientHold(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"recommended":"Go","options":[{"label":"Go"},{"label":"Not yet"}],"door":"one-way","blocking":true}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	s := newServedInboxWith(t, ask)
	runServedPage(t, s.page(t), answerCardJS+`
  const row = card(`+strconv.Quote(s.item)+`), to = row.dataset.answerTo;
  assert.strictEqual(row.dataset.oneWay, "true");
  const send = row.querySelector("[data-answer]"), go = pick(row, "Go");
  // The recommended option does not start chosen on a one-way door.
  assert.ok(row.querySelectorAll("[data-option], [data-own-words]").every(n => !n.checked && !n.disabled), "a one-way door starts with an answer chosen");
  assert.ok(send.disabled && send.textContent === "Choose an answer", "the bar can send with nothing chosen: " + send.textContent);
  choose(go);
  assert.ok(!send.disabled && send.textContent === "Send answer A");
  assert.strictEqual(row.querySelector("[data-answer-say]").textContent, "Sends Go to " + to + " after your passkey. It is sent at once: there is no undo.");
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

// Review finding: a one-way question that changed after the page drew it
// kept Try again, which could never work. The passkey challenge refuses it
// with the outcome "changed", and the card says "The question changed.
// Reload the page." with no Try again and no command for the old answer.
func TestOneWayAnswerToAChangedQuestionOffersNoSecondTry(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"recommended":"Go","options":[{"label":"Go"},{"label":"Not yet"}],"door":"one-way","blocking":true}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	s := newServedInboxWith(t, ask)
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
