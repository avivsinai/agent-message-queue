package main

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func readHistoryHTML(t *testing.T, testHTTP *historyViewHTTPTest) string {
	t.Helper()
	w := httptest.NewRecorder()
	testHTTP.handler.ServeHTTP(w, httptest.NewRequest("GET", "http://host/token/", nil))
	if w.Code != 200 {
		t.Fatalf("page response = %d", w.Code)
	}
	body := w.Body.String()
	for _, raw := range []string{historyPrivateSession, historyPrivateSource} {
		if strings.Contains(body, raw) {
			t.Fatalf("raw history attribution entered page output: %q", raw)
		}
	}
	return body
}

func readPublishedMachineHistory(t *testing.T, testHTTP *historyViewHTTPTest) board.MachineHistory {
	t.Helper()
	w := httptest.NewRecorder()
	testHTTP.handler.ServeHTTP(w, httptest.NewRequest("GET", "http://host/token/model.json", nil))
	if w.Code != 200 {
		t.Fatalf("model response = %d", w.Code)
	}
	var body struct {
		History *board.MachineHistory `json:"machine_history"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.History == nil {
		t.Fatal("model omitted machine history")
	}
	return *body.History
}

func TestServeMachineHistoryTracksPublicationFailureAndRecovery(t *testing.T) {
	t.Parallel()
	testHTTP := newHistoryViewHTTPTest(t, func(store edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error) {
		return store, nil
	})
	view, err := boardusage.DecodeHistoryView(mustReadHistoryFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	view.Pass = nil
	data, err := boardusage.EncodeHistoryView(view)
	if err != nil {
		t.Fatal(err)
	}
	if err := testHTTP.store.SaveHistoryView(data); err != nil {
		t.Fatal(err)
	}
	writeHistoryFixtureJournal(t, testHTTP.store, &edge.HistoryPublishAttempt{At: *testHTTP.clock})
	journal, err := testHTTP.store.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	fresh := readPublishedMachineHistory(t, testHTTP)
	if fresh.Stale || fresh.PublicationErrorCode != "" || fresh.State != "last complete" {
		t.Fatalf("healthy publication = %+v", fresh)
	}
	testHTTP.advance(5 * time.Minute)
	idle := readPublishedMachineHistory(t, testHTTP)
	if idle.Stale || idle.State != "last complete" || idle.PublishedAgeSeconds == nil || *idle.PublishedAgeSeconds != 300 {
		t.Fatalf("healthy idle publication became stale: %+v", idle)
	}
	page := readHistoryHTML(t, testHTTP)
	for _, unwanted := range []string{"Usage 5 min old, STALE.", "History publication is overdue", "The newest history publication failed", "Errors: ."} {
		if strings.Contains(page, unwanted) {
			t.Errorf("healthy idle publication shows %q", unwanted)
		}
	}
	if !strings.Contains(page, "Usage 5 min old.") {
		t.Fatal("healthy history publication age is missing")
	}
	testHTTP.advance(16 * time.Minute)
	stale := readPublishedMachineHistory(t, testHTTP)
	if !stale.Stale || stale.State != "stale" || stale.PublishedAgeSeconds == nil || *stale.PublishedAgeSeconds != 1260 {
		t.Fatalf("stopped publication did not age: %+v", stale)
	}
	if stale.CostUSD == nil || math.Abs(*stale.CostUSD-0.86) > 1e-9 {
		t.Fatalf("stopped publication discarded valid totals: %+v", stale)
	}
	page = readHistoryHTML(t, testHTTP)
	for _, wanted := range []string{"Usage 21 min old, STALE.", "The usage history is late: no update came within twice the usual time."} {
		if !strings.Contains(page, wanted) {
			t.Errorf("stopped publication page lacks %q", wanted)
		}
	}
	journal.HistoryPublish = &edge.HistoryPublishAttempt{At: *testHTTP.clock, ErrorCode: "history_write"}
	if err := testHTTP.store.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}
	failed := readPublishedMachineHistory(t, testHTTP)
	if !failed.Stale || failed.State != "stale" || failed.PublicationErrorCode != "history_write" {
		t.Fatalf("write failure did not change the rendered state: %+v", failed)
	}
	if failed.CostUSD == nil || math.Abs(*failed.CostUSD-0.86) > 1e-9 {
		t.Fatalf("failed publication discarded valid totals: %+v", failed)
	}
	page = readHistoryHTML(t, testHTTP)
	cause := strings.Index(page, "The newest usage history update failed: the history could not be saved.")
	disclosure := strings.Index(page, "<summary>History status</summary>")
	if cause < 0 || disclosure < 0 || cause < disclosure {
		t.Fatal("publication cause is not inside the closed History status section")
	}
	// The page names the normalized cause in plain words, never the raw code.
	if !strings.Contains(page, "Cause: the history could not be saved.") || strings.Contains(page, "history_write") {
		t.Fatal("publication failure did not expose its normalized cause")
	}
	testHTTP.advance(2 * time.Second)
	journal.HistoryPublish = &edge.HistoryPublishAttempt{At: *testHTTP.clock}
	if err := testHTTP.store.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}
	healthy := readPublishedMachineHistory(t, testHTTP)
	if healthy.Stale || healthy.PublicationErrorCode != "" || healthy.State != "last complete" {
		t.Fatalf("healthy recovery did not reach the view: %+v", healthy)
	}
	if reads := testHTTP.store.reads.Load(); reads != 1 {
		t.Fatalf("metadata-only status changes re-read the view %d times", reads)
	}
}
