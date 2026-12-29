package board

import (
	"os/exec"
	"strings"
	"testing"
)

func TestOneWayAnswerClickUsesSignoffWithoutClientHold(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	block := pageScriptBlock(t, `content.addEventListener("click", async function (event) {
      var button = event.target.closest("[data-option],`, "\n    content.addEventListener(\"click\", async function (event) {\n      var button = event.target.closest(\"[data-overrule-option]\")")
	harness := `const assert = require("assert");
var click, signoffCalls = 0, holds = 0, fetches = 0, terminalAnswers = 0;
var row = {dataset:{question:"q-1", oneWay:"true", questionDigest:"sha256:displayed"}, querySelector(){return null;}};
var button = {dataset:{option:"Go"}, disabled:false, textContent:"Choose Go",
  hasAttribute(name){return name === "data-option";},
  closest(selector){if (selector === "[data-question]") return row; return button;}, setAttribute(){}, removeAttribute(){}};
var content = {addEventListener(name, fn){if (name === "click") click = fn;}};
var answerRows = new Map(), answerDeliveries = new Map();
Object.defineProperty(globalThis, "navigator", {value:{onLine:true}, configurable:true});
function holdThenSend() { holds++; }
var document = {body:{dataset:{answerHoldMs:"15000"}}};
function disable() {}
function stale() { return false; }
function result() {}
function notSent() { terminalAnswers++; }
function rememberDelivery() {}
function markChosen() {}
function labelNode(button) { return button; }
function fetch() { fetches++; throw new Error("ordinary answer POST reached"); }
var page = {token(){return "token";}, async signoff(target, payload, report) { signoffCalls++; report("Not sent: no passkey.", true, true); assert.strictEqual(target, row); assert.strictEqual(payload.option, "Go"); assert.strictEqual(payload.expect, "sha256:displayed"); return null; }};
` + block + `
(async function () {
  await click({target:button});
  assert.strictEqual(signoffCalls, 1);
  assert.strictEqual(holds, 0);
  assert.strictEqual(fetches, 0);
  // Review finding: a computer without a passkey store hid the terminal answer.
  assert.strictEqual(terminalAnswers, 1);
  console.log("one-way click uses signoff without a client hold");
})().catch(function (err) { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("one-way click: %v\n%s", err, output)
	}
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
      return {ok: true, json: async function () { return {nonce: "nonce", challenge: "AAAA", credential_id: "Y3JlZA", rp_id: "localhost"}; }};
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
  assert.strictEqual(await refused(row, {action: "answer"}, function (message, error, flag) { unavailable.push(message, error, flag); }), null);
  assert.deepStrictEqual(unavailable, ["Not sent: no passkey.", true, true]);
  assert(!lost.reports.some(function (message) { return message.includes("Not sent"); }), lost.reports.join("|"));
})().catch(function (err) { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("signoff page: %v\n%s", err, output)
	}
}
