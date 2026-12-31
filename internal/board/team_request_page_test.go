package board

import (
	"os/exec"
	"strings"
	"testing"
)

func TestTeamRequestSignoffPageCarriesActionID(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	harness := `const assert = require("assert");
` + assetText(t, "signoff.js") + `
function bytes(value) { return Uint8Array.from(Buffer.from(value)).buffer; }
var row = {closest() { return {dataset: {writeToken: "token"}}; }};
var posts = [];
var flow = amqSignoffFlow({
  fetch: async function (path, options) {
    posts.push({path: path, body: JSON.parse(options.body)});
    if (path === "signoff/answer") return {ok: true, json: async function () { return {id: "notice", outcome: "created", ok: true}; }};
    return {ok: true, json: async function () { return {nonce: "nonce", challenge: "AAAA", credential_ids: ["Y3JlZA"], rp_id: "localhost"}; }};
  },
  credentials: {get: async function () { return {rawId: bytes("cred"), response: {clientDataJSON: bytes("client"), authenticatorData: bytes("auth"), signature: bytes("signature")}}; }}
});
(async function () {
  var id = "A-01234567-abcdefabcdef";
  var result = await flow(row, {action: "team.create", action_id: id, item: id, option: "Approve", expect: "sha256:plan"}, function () {});
  assert.strictEqual(result.reply.outcome, "created");
  assert.strictEqual(posts.length, 2);
  posts.forEach(function (post) { assert.strictEqual(post.body.action_id, id, post.path + " lost action_id"); });
  assert.strictEqual(posts[1].body.item, id);
  assert.strictEqual(posts[1].body.option, "Approve");
})().catch(function (err) { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("team request signoff page: %v\n%s", err, output)
	}
}
