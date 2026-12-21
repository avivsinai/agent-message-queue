package main

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func mustReadHistoryFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "board", "testdata", "usage-history-complete.json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeHistoryFixtureJournal(t *testing.T, store edge.HistoryViewPersistence, publication *edge.HistoryPublishAttempt) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "board", "testdata", "usage-history-journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	var journal edge.Journal
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatal(err)
	}
	journal.HistoryPublish = publication
	if err := store.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}
}

func TestServeMachineHistoryProjectsVerifiedView(t *testing.T) {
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
	writeHistoryFixtureJournal(t, testHTTP.store, nil)
	testHTTP.decorate = func(model board.Model) board.Model {
		model.Conversations = []board.Conversation{
			{Session: "alpha", Handle: "red-seat", Provider: "claude", ID: "native-red", State: "ready"},
			{Session: "lab", Handle: "blue-seat", Provider: "pi", ID: "native-blue", State: "revoked"},
		}
		model.Roster = []board.RosterSession{
			{Session: "alpha", Agents: []board.RosterAgent{{RosterEntry: board.RosterEntry{Session: "alpha", Handle: "red-seat", Role: "code_reviewer", Harness: "claude"}}}},
			{Session: "lab", Agents: []board.RosterAgent{{RosterEntry: board.RosterEntry{Session: "lab", Handle: "blue-seat", Role: "coder", Harness: "pi"}}}},
		}
		return model
	}
	read := func() *board.MachineHistory {
		t.Helper()
		w := httptest.NewRecorder()
		testHTTP.handler.ServeHTTP(w, httptest.NewRequest("GET", "http://host/token/model.json?history_window=all", nil))
		if w.Code != 200 {
			t.Fatalf("model response = %d", w.Code)
		}
		var body struct {
			MachineHistory *board.MachineHistory `json:"machine_history"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.MachineHistory
	}
	first := read()
	if first == nil || first.CostUSD == nil || math.Abs(*first.CostUSD-0.86) > 1e-9 || first.IndexRevision != 42 {
		t.Fatalf("first projected view = %+v", first)
	}
	if first.Pass.State != "complete" {
		t.Fatalf("first served pass = %+v, want complete", first.Pass)
	}
	if len(first.Teams) != 2 {
		t.Fatalf("declared teams did not reach the serving view: %+v", first.Teams)
	}
	for _, team := range []struct{ name, handle, role, program string }{
		{"alpha", "red-seat", "code reviewer", "claude"},
		{"lab", "blue-seat", "coder", "pi"},
	} {
		found := false
		for _, group := range first.Teams {
			for _, seat := range group.Seats {
				if group.Name == team.name && seat.Handle == team.handle && seat.Role == team.role && seat.Program == team.program {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("missing served shared-seat metadata: %+v; teams: %+v", team, first.Teams)
		}
	}
	publicHistory, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"native-red", "native-blue", "native-unmapped", "/work/red", "/work/blue", "/work/orange"} {
		if strings.Contains(string(publicHistory), private) {
			t.Errorf("served history exposes %q", private)
		}
	}
	if reads := testHTTP.store.reads.Load(); reads != 1 {
		t.Fatalf("first valid view was read %d times", reads)
	}
	retained := testHTTP.cache.historySnapshot
	journal, err := testHTTP.store.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	journal.History = &edge.HistoryPass{State: "partial", StartedAt: journal.History.StartedAt.Add(time.Hour), FinishedAt: journal.History.FinishedAt.Add(time.Hour)}
	if err := testHTTP.store.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}
	updated := read()
	if updated == nil || updated.Pass.State != "partial" || updated.Pass.FinishedAt == nil || !updated.Pass.FinishedAt.Equal(journal.History.FinishedAt) {
		t.Fatalf("served pass did not reflect journal update: got=%+v want state=partial finished_at=%v", updated.Pass, journal.History.FinishedAt)
	}
	if retained.Pass != nil {
		t.Fatalf("journal join mutated the retained snapshot: %+v", retained.Pass)
	}
	_ = read()
	if reads := testHTTP.store.reads.Load(); reads != 1 {
		t.Fatalf("unchanged projection re-read the view: %d reads", reads)
	}
	if err := os.WriteFile(testHTTP.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(testHTTP.path, when, when); err != nil {
		t.Fatal(err)
	}
	last := read()
	if last == nil || last.CostUSD == nil || math.Abs(*last.CostUSD-0.86) > 1e-9 {
		t.Fatalf("last verified projection was lost: %+v", last)
	}
}
