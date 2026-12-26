package main

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

var optionBoxTag = regexp.MustCompile(`<[^>]*>`)

func optionBoxPageScript(t *testing.T, source, startMarker, endMarker string) string {
	t.Helper()
	start := strings.Index(source, startMarker)
	if start < 0 {
		t.Fatalf("inbox.js lacks %q", startMarker)
	}
	end := strings.Index(source[start:], endMarker)
	if end < 0 {
		t.Fatalf("inbox.js lacks %q after %q", endMarker, startMarker)
	}
	return source[start : start+end]
}

// The option box is the answer button. A click on its words posts the
// option's answer request, keeps the box's words, and delivers the same
// answer through the real CLI.
func TestOwnerOptionBoxClickSendsTheOptionAnswer(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to run the served Inbox script")
	}
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	page := f.serve(httptest.NewRequest("GET", "http://"+actionHost+"/read/", nil)).Body.String()

	token := regexp.MustCompile(`<section class="view view-inbox" id="inbox" data-write-token="([^"]+)"`).FindStringSubmatch(page)
	if token == nil {
		t.Fatal("live Inbox has no write token")
	}
	var question string
	for _, match := range regexp.MustCompile(`<article [^>]*data-question="([^"]+)"`).FindAllStringSubmatch(page, -1) {
		if key := html.UnescapeString(match[1]); strings.HasSuffix(key, "#"+f.opener) {
			question = key
		}
	}
	if question == "" {
		t.Fatal("live Inbox has no answerable card for the question")
	}
	box := regexp.MustCompile(`<button type="button" class="(option[^"]*)" data-option="Later" data-effect="([^"]*)"([^>]*)>(.*?)</button>`).FindStringSubmatch(page)
	if box == nil {
		t.Fatal("live Inbox has no option box button for Later")
	}
	words := strings.Join(strings.Fields(html.UnescapeString(optionBoxTag.ReplaceAllString(box[4], " "))), " ")
	if words != "B · Later" {
		t.Fatalf("option box words = %q, want %q", words, "B · Later")
	}
	attrs := []string{"data-option", "data-effect"}
	for _, field := range strings.Fields(box[3]) {
		name, _, _ := strings.Cut(field, "=")
		attrs = append(attrs, name)
	}
	if !slices.Contains(attrs, "disabled") {
		t.Fatalf("option box %q is not disabled before the live page enables it", box[3])
	}
	attrs = slices.DeleteFunc(attrs, func(name string) bool { return name == "disabled" })

	source, err := os.ReadFile("../../internal/board/web/inbox.js")
	if err != nil {
		t.Fatal(err)
	}
	helpers := optionBoxPageScript(t, string(source), "    // An option box is the answer button and keeps its words;", "    var answerRows = new Map();")
	click := optionBoxPageScript(t, string(source), "    content.addEventListener(\"click\", async function (event) {\n      var button = event.target.closest(\"[data-option], [data-answer]", "\n    content.addEventListener(\"click\", async function (event) {\n      var button = event.target.closest(\"[data-overrule-option]\")")
	quoted := func(value any) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	harness := `var click, captured = null, wordsSet = false, labels = [];
var classes = new Set(` + quoted(strings.Fields(box[1])) + `);
var state = {textContent:""};
var row;
var box = {dataset:{option:"Later", effect:` + quoted(html.UnescapeString(box[2])) + `}, disabled:false,
  classList:{contains(c){return classes.has(c);}, toggle(c, on){if (on) classes.add(c); else classes.delete(c);}},
  hasAttribute(name){return ` + quoted(attrs) + `.includes(name);},
  querySelector(s){return s === "[data-option-state]" ? state : null;},
  closest(s){if (s === "[data-question]") return row; if (s.includes("[data-option]")) return box; return null;},
  setAttribute(){}, removeAttribute(){}};
Object.defineProperty(box, "textContent", {get(){return ` + quoted(words) + `;}, set(){wordsSet = true;}});
var words = {closest(s){return box.closest(s);}};
row = {dataset:{question:` + quoted(question) + `}, querySelector(){return null;},
  querySelectorAll(s){return s.includes("[data-option]") ? [box] : [];}};
var content = {addEventListener(name, fn){if (name === "click") click = fn;}};
var answerRows = new Map(), answerDeliveries = new Map();
var page = {token() { return ` + quoted(html.UnescapeString(token[1])) + `; }};
Object.defineProperty(globalThis, "navigator", {value:{onLine:true}, configurable:true});
var window = {};
var document = {body:{dataset:{answerHoldMs:"0"}}};
function holdThenSend(target, ms, send) { send(false); }
function disable(target, disabled) { box.disabled = disabled; }
function stale() { return false; }
function result() {}
function rememberDelivery() {}
async function fetch(url, request) {
  labels.push(state.textContent);
  captured = {url:url, headers:request.headers, body:request.body};
  return {ok:true, status:200, json:async function () { return {id:"reply", recipient:"asker"}; }};
}
` + helpers + click + `
(async function () {
  await click({target:words});
  await new Promise(function (resolve) { setTimeout(resolve, 0); });
  console.log(JSON.stringify({request:captured, wordsSet:wordsSet, chosen:classes.has("is-chosen"), sendingLabel:labels[0], stateAfter:state.textContent}));
})().catch(function (err) { console.error(err); process.exit(1); });
`
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-")
	cmd.Stdin = strings.NewReader(harness)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("option box click: %v\n%s", err, output)
	}
	var clicked struct {
		Request struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
			Body    string            `json:"body"`
		} `json:"request"`
		WordsSet     bool   `json:"wordsSet"`
		Chosen       bool   `json:"chosen"`
		SendingLabel string `json:"sendingLabel"`
		StateAfter   string `json:"stateAfter"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(output), &clicked); err != nil {
		t.Fatalf("option box click output %q: %v", output, err)
	}
	if clicked.WordsSet || !clicked.Chosen || clicked.SendingLabel != "Sending…" || clicked.StateAfter != "" {
		t.Fatalf("option box state: words replaced %t, chosen %t, sending label %q, label after %q", clicked.WordsSet, clicked.Chosen, clicked.SendingLabel, clicked.StateAfter)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(clicked.Request.Body), &payload); err != nil {
		t.Fatal(err)
	}
	// The old "Choose Later" button posted exactly this request.
	if want := map[string]any{"action": "answer", "item": question, "option": "Later"}; clicked.Request.URL != "actions" || !maps.Equal(payload, want) {
		t.Fatalf("option box posted %s %v, want actions %v", clicked.Request.URL, payload, want)
	}

	r := httptest.NewRequest("POST", "http://"+actionHost+"/read/"+clicked.Request.URL, strings.NewReader(clicked.Request.Body))
	for name, value := range clicked.Request.Headers {
		r.Header.Set(name, value)
	}
	r.Header.Set("Origin", "http://"+actionHost)
	w := f.serve(r)
	var reply board.AnswerResult
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || w.Code != http.StatusOK {
		t.Fatalf("option box answer: HTTP %d %s", w.Code, w.Body.String())
	}
	entries := f.answers(t)
	if len(entries) != 1 {
		t.Fatalf("delivered %d answers, want 1", len(entries))
	}
	e := entries[0]
	if reply.Recipient != "asker" || reply.ID != e.ID || e.From != "user" || !slices.Equal(e.To, []string{"asker"}) || e.Thread != "publish" || !slices.Equal(e.Refs, []string{f.opener}) || strings.TrimSuffix(e.Body, "\n") != "Later" {
		t.Fatalf("reply %+v, delivered %+v", reply, e)
	}

	var static bytes.Buffer
	if err := board.WriteHTML(&static, f.model, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(static.String(), `<button type="button" class="option`) || !strings.Contains(static.String(), `<div class="option"><span class="option-head">B · Later</span>`) {
		t.Fatal("read-only page must show the Later box as text, not as a button")
	}
}
