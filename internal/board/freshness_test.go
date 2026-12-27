package board

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"strings"
	"testing"
	"time"
)

// A stopped watch left 40-hour-old cap and seat facts
// looking current. All read-only faces age that same publication, without a
// source read or a new synchronous status check.
func TestSnapshotAgingReachesTextJSONPaneAndHTML(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	s := Snapshot{Schema: SnapshotSchema, Generation: 8571, PublishedAt: now.Add(-40 * time.Hour), Input: Input{Config: DefaultConfig()}}
	dir := t.TempDir()
	identity, err := fsq.StableTreeIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.BaseRoot, s.BaseRootID, s.ProjectID = dir, identity, "copy"
	s.Tasks, s.Anchors, s.Aliases, s.Messages = map[string]Task{}, map[string]string{}, map[string]string{}, map[string]Message{}
	s.Input.Results = []NamedResult{{Name: "github", Result: Result{Status: StatusDegraded, ReadFailed: true, Detail: "read failed"}}}
	s.Dismissed, s.ActionCancelled, s.Withdrawals, s.Facts = map[string]bool{}, map[string]bool{}, map[string]string{}, map[string]AliasFact{}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	stored, err := (Store{Dir: dir, BaseRoot: dir, BaseRootID: identity}).Read()
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Input.Results[0].Result.ReadFailed {
		t.Fatal("the serialized source result lost its read failure")
	}
	m := stored.Project(DefaultConfig(), now, "test")
	if !m.Stale || m.PublishedAgeSeconds != 40*60*60 {
		t.Fatalf("stale=%v age=%d", m.Stale, m.PublishedAgeSeconds)
	}
	pane, err := PaneJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Stale bool  `json:"stale"`
		Age   int64 `json:"published_age_seconds"`
	}
	if err := json.Unmarshal(pane, &doc); err != nil || !doc.Stale || doc.Age != 40*60*60 {
		t.Fatalf("pane=%s", pane)
	}
	for _, want := range []string{`"stale":true`, `"read_failed":true`} {
		if !bytes.Contains(pane, []byte(want)) {
			t.Fatalf("pane lacks %s: %s", want, pane)
		}
	}
	fresh := m
	fresh.Stale, fresh.PublishedAt, fresh.GeneratedAt, fresh.PublishedAgeSeconds = false, now, now, 0
	freshJSON, err := json.Marshal(fresh)
	if err != nil || !bytes.Contains(freshJSON, []byte(`"stale":false`)) {
		t.Fatalf("fresh JSON lacks its explicit verdict: %s", freshJSON)
	}
	var text bytes.Buffer
	if err := WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	wanted := "STALE: published 40 h ago (2026-11-23T20:00:00Z). Every number below is from then. Run amq-board sync."
	if first, _, _ := strings.Cut(text.String(), "\n"); first != wanted {
		t.Fatalf("text face first line: %q", first)
	}
	var page bytes.Buffer
	if err := WriteHTML(&page, m, "regenerate"); err != nil {
		t.Fatal(err)
	}
	// The page says the same in plain words and offers the command only as a copy button.
	if !strings.Contains(page.String(), `<span data-stale-text>This board is out of date: it was last updated 40 h ago. Every number below is from then.`) || strings.Contains(page.String(), "Run amq-board sync") {
		t.Fatalf("no plain old publication banner")
	}
	// The stopped-watch page also needs seconds, not Go's nanosecond duration,
	// for its existing timer to cross the configured bound in real time.
	if !strings.Contains(page.String(), `id="freshness-window"> 1800 </script>`) {
		t.Fatalf("the browser freshness bound is not seconds")
	}
}

func TestUnknownPublicationHTMLKeepsUnknownMastAndAlert(t *testing.T) {
	model := Model{Generation: 1, Config: DefaultConfig(), GeneratedAt: time.Now(), Stale: true}
	page := buildPage(model, "")
	if page.Generated != "" || page.Confirmed != "" || page.Clock != "unknown time" {
		t.Fatalf("unknown publication mast = Generated %q, Confirmed %q, Clock %q", page.Generated, page.Confirmed, page.Clock)
	}
	var html bytes.Buffer
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "This board is out of date: its last update time is not known.") {
		t.Fatalf("unknown publication alert is missing")
	}
	if !strings.Contains(html.String(), `<time id="live-time" class="sr-only">unknown time</time>`) {
		t.Fatalf("header invents a publication timestamp")
	}
	if strings.Contains(html.String(), "STALE: published 0s ago") {
		t.Fatalf("unknown publication became a zero-second age")
	}
}

// Review finding: user report on the v0.288.0 board: "Live, updated 5m ago" kept growing while syncs succeeded, because the age counted from published_at, not the last sync confirmation.
func TestLiveAgeUsesLatestConfirmation(t *testing.T) {
	block := pageScriptBlock(t, "  function liveAge() {", "\n  function syncLiveStatus()")
	harness := `
const vm = require("vm");
const now = Date.parse("2026-12-21T20:00:00Z");
const context = {
  publishedAt: now - 300000,
  confirmedAt: now - 15000,
  Date: {now(){return now;}},
  ageText(value){return Math.round(value / 60000) + "m";}
};
vm.createContext(context);
vm.runInContext(SOURCE, context);
if (context.liveAge() !== "15 s ago") throw new Error("live age = " + context.liveAge());
`
	runPageScript(t, harness, block)
}

func TestUnknownPublicationBrowserTickKeepsUnknownAlert(t *testing.T) {
	model := Model{Generation: 1, Config: DefaultConfig(), GeneratedAt: time.Now(), Stale: true}
	page := buildPage(model, "")
	block := pageScriptBlock(t, "  var timeNode =", "  if (!live) { return; }")
	harness := `
const vm = require("vm");
let timer;
let classChanges = 0;
const alertText = ALERT;
const staleNode = {hidden: false, textContent: alertText};
const timeNode = {dateTime: PUBLISHED, dataset: {confirmed: CONFIRMED}};
const freshnessNode = {textContent: "1800"};
const root = {style: {setProperty: function () {}}};
const document = {
  documentElement: {classList: {toggle: function () { classChanges++; }}},
  querySelector: function (selector) {
    if (selector === ".snapshot-stale") { return staleNode; }
    return null;
  },
  getElementById: function (id) {
    if (id === "live-time") { return timeNode; }
    if (id === "freshness-window") { return freshnessNode; }
    return null;
  }
};
const window = {setInterval: function (fn) { timer = fn; }};
const context = {document, window, root, syncLiveStatus(){}};
vm.createContext(context);
vm.runInContext(SOURCE, context);
if (typeof timer !== "function") { throw new Error("tick timer was not installed"); }
timer();
if (staleNode.textContent !== alertText) { throw new Error("tick changed the unknown alert to: " + staleNode.textContent); }
if (classChanges !== 0) { throw new Error("tick changed snapshot freshness without a publication timestamp"); }
`
	harness = strings.Replace(harness, "ALERT", strconv.Quote(StalenessText(model)), 1)
	harness = strings.Replace(harness, "PUBLISHED", strconv.Quote(page.Generated), 1)
	harness = strings.Replace(harness, "CONFIRMED", strconv.Quote(page.Confirmed), 1)
	runPageScript(t, harness, block)
}
