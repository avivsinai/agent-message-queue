package board

import (
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A dismissed message leaves the rows and the count of Messages, and stays
// readable in a closed list with its way back. Only a message that asks for
// nothing gets the button or hides: an old mark on another kind does nothing.
func TestInboxMovesDismissedMessagesToTheirOwnList(t *testing.T) {
	now := requestNow
	message := func(id, kind, subject string, ago time.Duration) Message {
		m := requestMessage(id, kind, "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-ago))
		m.Subject = subject
		return m
	}
	kept, old, idea := message("kept", "status", "Build report", time.Minute), message("old", "status", "Build report", time.Hour), message("idea", "brainstorm", "An idea", 2*time.Hour)
	question := message("ask", "question", "Which one?", 3*time.Hour)
	all := []Message{kept, old, idea, question}
	s := requestSnapshot(all...)
	s.Dismissed[old.Key], s.Dismissed[idea.Key] = true, true
	for i := range dismissedViewLimit {
		m := message(fmt.Sprintf("older-%d", i), "status", "Older report", 4*time.Hour+time.Duration(i)*time.Minute)
		s.Messages[m.Key], s.Dismissed[m.Key] = m, true
		all = append(all, m)
	}
	s.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "collab", OpenCount: len(all), OldestAgeSeconds: (5 * time.Hour).Seconds()}}
	page := func(token string) string {
		t.Helper()
		var out strings.Builder
		if err := writeLiveHTML(&out, s.Project(DefaultConfig(), now, "test"), token, ""); err != nil {
			t.Fatal(err)
		}
		return withoutEmbeddedAssets(out.String())
	}
	html := page("write-token")
	open, dismissed, found := strings.Cut(html, `id="inbox-messages-dismissed"`)
	if !found || !strings.Contains(html, `data-tab="inbox/mail">Messages<span class="tab-count">2</span></a>`) || !strings.Contains(open, "Which one?") {
		t.Fatal("the Messages count, the dismissed list or the question is wrong")
	}
	rows := regexp.MustCompile(`(?s)<article class="message-row".*?</article>`)
	shown := rows.FindAllString(open, -1)
	if len(shown) != 2 || strings.Contains(shown[0], "body old") || !strings.Contains(shown[0], `data-message-action="message.dismiss"`) || !strings.Contains(shown[0], publicMessageKey(kept.Key, s.labelKey)) ||
		!strings.Contains(shown[1], "An idea") || strings.Contains(shown[1], "<button") {
		t.Fatalf("open rows are wrong: %q", shown)
	}
	put := rows.FindAllString(dismissed, -1)
	if len(put) != 2 || !strings.Contains(put[0], "body old") || !strings.Contains(put[0], `data-message-action="message.restore"`) || !strings.Contains(put[1], ">Bring back 19 messages</button>") ||
		!strings.Contains(dismissed, "<summary>Dismissed (21)</summary>") || !strings.Contains(dismissed, "1 older not shown.") {
		t.Fatalf("dismissed rows are wrong: %q", put)
	}
	if strings.Contains(page(""), "data-message-action") {
		t.Fatal("a page that cannot write has a Dismiss button")
	}
}

func TestDismissButtonSendsTheShownMessagesOnce(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the Dismiss button")
	}
	block := pageScriptBlock(t, "    function showMessageActions() {", "\n    function auditContext")
	harness := `
const vm = require("vm");
const requests = [], said = [];
let click, updates = 0, focused = "", answer = {ok:false, status:409, json:async()=>({reason:"it can still need an answer"})};
const line = {textContent:"", classList:{toggle(name, on){line.error = on;}}};
const summary = {focus(){focused = "next";}};
const next = {id:"next", hidden:false, closest(){return null;}, querySelector(){return summary;}};
const row = {id:"row", hidden:false, isConnected:true, querySelector(){return line;}};
row.parentNode = {querySelectorAll(){return [row, next];}};
const button = {hidden:true, disabled:false, dataset:{messageAction:"message.dismiss", payload:'{"keys":["a#1","a#2"]}'}, setAttribute(){}, removeAttribute(){},
  closest(selector){return selector === "[data-message-action]" ? button : row;}};
const context = {
  content:{querySelectorAll(){return [button];}, addEventListener(name, fn){click = fn;}},
  page:{token(){return "token";}, say(text){said.push(text);}, async update(){if (++updates === 1) { return; } row.isConnected = false; context.document.activeElement = context.content;}},
  setTimeout(fn){setImmediate(fn);},
  document:{body:{}, activeElement:null, getElementById(id){return id === "next" ? next : null;}, querySelector(){return null;}},
  async fetch(url, init){requests.push({url, init}); return answer;}};
vm.createContext(context);
` + "vm.runInContext(" + strconv.Quote(block) + ", context);\n" + `
const settle = () => new Promise(resolve => setImmediate(resolve));
(async function(){
  if (button.hidden) throw new Error("the script did not show the button");
  click({target:button});
  await settle();
  if (button.disabled || !line.error || line.textContent !== "Not done: it can still need an answer." || updates) throw new Error("a refusal is not shown in the row");
  answer = {ok:true, status:200, json:async()=>({ok:true})};
  click({target:button});
  click({target:button});
  await settle(); await settle(); await settle();
  if (requests.length !== 2) throw new Error("a double press sent twice");
  const request = requests[1], body = JSON.parse(request.init.body);
  if (request.url !== "actions" || request.init.headers["X-AMQ-Write-Token"] !== "token" || body.action !== "message.dismiss" || body.payload !== button.dataset.payload) throw new Error("wrong owner request");
  // The first update found another check running and changed nothing.
  if (updates !== 2 || focused !== "next" || said.at(-1) !== "Dismissed.") throw new Error("the page did not update, move the focus or say the result");
})().catch(function(err){console.error(err);process.exit(1);});
`
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Dismiss button: %v\n%s", err, out)
	}
}
