package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http/httptest"
	"slices"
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
	data, err := boardusage.EncodeHistoryView(view)
	if err != nil {
		t.Fatal(err)
	}
	if err := testHTTP.store.SaveHistoryView(data); err != nil {
		t.Fatal(err)
	}
	journal := edge.Journal{History: view.Pass, HistoryPublish: &edge.HistoryPublishAttempt{At: *testHTTP.clock}}
	if err := testHTTP.store.SaveJournal(journal); err != nil {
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
	for _, wanted := range []string{"Usage 21 min old, STALE.", "History publication is overdue. No attempt arrived within twice the publication cadence."} {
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
	cause := strings.Index(page, "History document write failed (history_write).")
	disclosure := strings.Index(page, "<summary>History status</summary>")
	if cause < 0 || disclosure < 0 || cause < disclosure {
		t.Fatal("publication cause is not inside the closed History status section")
	}
	if !strings.Contains(page, "Errors: history_write.") || strings.Contains(page, "Errors: .") {
		t.Fatal("publication failure did not expose its normalized code")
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

	pass := *view.Pass
	pass.State = "complete"
	pass.ErrorCodes = nil
	viewHash := sha256.Sum256(data)
	emptyCodes := []string{}
	journal.History = &pass
	journal.HistoryPublish = &edge.HistoryPublishAttempt{
		At: *testHTTP.clock, SourceTime: &view.SourceTime, ViewPass: &pass,
		ViewErrorCodes: &emptyCodes, ViewSHA256: hex.EncodeToString(viewHash[:]),
	}
	collectorPass := pass
	collectorPass.State = "partial"
	collectorPass.More = true
	collectorPass.ErrorCodes = []string{"cache_read"}
	journal.History = &collectorPass
	if err := testHTTP.store.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}
	recovered := readPublishedMachineHistory(t, testHTTP)
	if len(recovered.ErrorCodes) != 0 || recovered.State == "failed" {
		t.Fatalf("persisted empty overlay retained old errors: %+v", recovered)
	}
	journal.HistoryPublish.ViewSHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	if err := testHTTP.store.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}
	for rebuild := 0; rebuild < 2; rebuild++ {
		staleOverlay := readPublishedMachineHistory(t, testHTTP)
		if !slices.Equal(staleOverlay.ErrorCodes, view.ErrorCodes) || !staleOverlay.SourceTime.Equal(view.SourceTime) {
			t.Fatalf("unbound journal changed document metadata on rebuild %d: %+v", rebuild+1, staleOverlay)
		}
		if staleOverlay.Pass.State != view.Pass.State || !slices.Equal(staleOverlay.Pass.ErrorCodes, view.Pass.ErrorCodes) {
			t.Fatalf("unbound journal changed document pass on rebuild %d: %+v", rebuild+1, staleOverlay.Pass)
		}
		testHTTP.advance(2 * board.ServeEvery)
	}

	// A fresh reader must bind persisted recovery to the document it just read.
	freshReader := newHistoryViewHTTPTest(t, func(store edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error) { return store, nil })
	freshReader.view.ErrorCodes = []string{"cache_read"}
	freshReader.view.Pass.ErrorCodes = []string{"cache_read"}
	freshReader.view.Pass.State = "partial"
	freshData, err := boardusage.EncodeHistoryView(freshReader.view)
	if err != nil {
		t.Fatal(err)
	}
	if err := freshReader.store.SaveHistoryView(freshData); err != nil {
		t.Fatal(err)
	}
	freshHash := sha256.Sum256(freshData)
	freshPass := *freshReader.view.Pass
	freshPass.State, freshPass.ErrorCodes = "complete", nil
	freshPass.More = false
	if err := freshReader.store.SaveJournal(edge.Journal{History: &freshPass, HistoryPublish: &edge.HistoryPublishAttempt{
		At: *freshReader.clock, SourceTime: &freshReader.view.SourceTime, ViewPass: &freshPass,
		ViewErrorCodes: &emptyCodes, ViewSHA256: hex.EncodeToString(freshHash[:]),
	}}); err != nil {
		t.Fatal(err)
	}
	coldRecovered := readPublishedMachineHistory(t, freshReader)
	if len(coldRecovered.ErrorCodes) != 0 || coldRecovered.Pass.State != "complete" {
		t.Fatalf("cold reader ignored bound recovery: %+v", coldRecovered)
	}
	if reads := freshReader.store.reads.Load(); reads != 1 {
		t.Fatalf("cold reader read the document %d times", reads)
	}
}
