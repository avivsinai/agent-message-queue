package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type historyViewReadCounter struct {
	edge.HistoryViewPersistence
	stats, reads atomic.Int32
	t            *testing.T
}

func (s *historyViewReadCounter) StatHistoryView() (int64, int64, error) {
	s.stats.Add(1)
	return s.HistoryViewPersistence.StatHistoryView()
}

func (s *historyViewReadCounter) LoadHistoryView() ([]byte, bool, error) {
	s.reads.Add(1)
	return s.HistoryViewPersistence.LoadHistoryView()
}

func (s *historyViewReadCounter) LoadIndex() (edge.HistoryIndex, error) {
	s.t.Error("serve read the transcript index")
	return edge.HistoryIndex{}, errors.New("unexpected transcript index read")
}

func (s *historyViewReadCounter) LoadRecord(string) (edge.HistoryRecord, bool, error) {
	s.t.Error("serve read a transcript record")
	return edge.HistoryRecord{}, false, errors.New("unexpected transcript record read")
}

func testHistoryView(t *testing.T, revision uint64) boardusage.HistoryViewSnapshot {
	t.Helper()
	start := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	zero := 0.0
	return boardusage.HistoryViewSnapshot{
		Schema: boardusage.HistoryViewSchema,
		Merge: boardusage.HistoryMerge{
			Buckets: []boardusage.HistoryBucket{{
				Time: start.Add(-time.Hour), Model: "generic-model", Harness: "pi", Session: historyPrivateSession, Cwd: historyPrivateSource,
				CostKind: boardusage.ListPrice,
				Counts:   boardusage.Counts{In: 12, Out: 3, CacheRead: 5, CacheWrite: 4, CacheWrite1h: 2, Cost: &zero, CostKind: boardusage.ListPrice},
			}},
			Stats: boardusage.HistoryMergeStats{Revision: revision, Rows: 1, Pending: true, CacheHit: true, More: true, Full: true, UnindexedFiles: 4},
		},
		Pass: &edge.HistoryPass{State: "partial", FilesDiscovered: 4, FilesRead: 1, FilesReused: 3, BytesRead: 1024, More: true,
			StartedAt: start.Add(-time.Second), FinishedAt: start, ErrorCodes: []string{}},
		SourceTime: start, ErrorCodes: []string{},
	}
}

const (
	historyPrivateSession = "native-raw-history-id"
	historyPrivateSource  = "/work/hidden-history-source"
)

func TestServeHistoryViewRefreshesByStampAndKeepsLastGood(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = facts.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := facts.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files, err := usagecache.New(filepath.Join(base, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := files.History()
	if err != nil {
		t.Fatal(err)
	}
	store := &historyViewReadCounter{HistoryViewPersistence: history.(edge.HistoryViewPersistence), t: t}
	view := testHistoryView(t, 42)
	data, err := boardusage.EncodeHistoryView(view)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveHistoryView(data); err != nil {
		t.Fatal(err)
	}
	var historyOpens atomic.Int32
	cache := &serveSnapshot{store: &facts, now: time.Now, generation: initial.Generation, state: initial,
		history: func() (edge.HistoryViewPersistence, error) { historyOpens.Add(1); return store, nil }}
	live := board.Live{Load: func() (board.FileConfig, []string) { return board.DefaultFileConfig(), nil }, Now: time.Now, Ctx: ctx,
		Logf: func(string, ...any) {}, Build: serveBuilder(cache, time.Now, t.Logf, func() { t.Error("unexpected stop") }), ReadyBytes: cache.ready}
	live.ReadRequests()
	handler := live.Handler("token", "host")
	readView := func() (*boardusage.HistoryViewSnapshot, bool, string) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "http://host/token/model.json", nil))
		if w.Code != 200 {
			t.Fatalf("model response = %d", w.Code)
		}
		body := w.Body.String()
		for _, raw := range []string{historyPrivateSession, historyPrivateSource} {
			if strings.Contains(body, raw) {
				t.Fatalf("raw history attribution entered HTTP output: %q", raw)
			}
		}
		cache.mu.Lock()
		defer cache.mu.Unlock()
		return cache.historySnapshot, cache.historyUnavailable, body
	}
	first, unavailable, _ := readView()
	if first == nil || first.Merge.Stats.Revision != 42 || !first.Merge.Stats.Pending || !first.Merge.Stats.Full || unavailable || store.reads.Load() != 1 {
		t.Fatalf("first valid view = %+v, unavailable=%t reads=%d", first, unavailable, store.reads.Load())
	}
	if first.Pass == nil || first.Pass.State != "partial" {
		t.Fatalf("availability was lost: %+v", first.Pass)
	}
	_, _, _ = readView()
	if store.reads.Load() != 1 || store.stats.Load() < 2 {
		t.Fatalf("unchanged view was re-read: reads=%d stats=%d", store.reads.Load(), store.stats.Load())
	}
	if _, _, err = store.StatHistoryView(); err != nil {
		t.Fatal(err)
	}
	view.Merge.Stats.Revision++
	view.SourceTime = view.SourceTime.Add(time.Minute)
	data, err = boardusage.EncodeHistoryView(view)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SaveHistoryView(data); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "usage", "history-v1", "view.json")
	when := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	updated, unavailable, _ := readView()
	if updated == nil || updated.Merge.Stats.Revision != 43 || unavailable || store.reads.Load() != 2 {
		t.Fatalf("updated view = %+v, unavailable=%t reads=%d", updated, unavailable, store.reads.Load())
	}
	if err := os.WriteFile(path, []byte(`{"schema":999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	when = when.Add(time.Second)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	failed, unavailable, _ := readView()
	if failed == nil || failed.Merge.Stats.Revision != 43 || !unavailable || !failed.Merge.Stats.Pending {
		t.Fatalf("last good view was discarded: %+v, unavailable=%t", failed, unavailable)
	}
	_, _, _ = readView()
	if store.reads.Load() != 3 {
		t.Fatalf("known invalid document was read again without a stamp change: %d", store.reads.Load())
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	missing, unavailable, _ := readView()
	if missing != nil || unavailable {
		t.Fatalf("missing document did not become a distinct empty reading state: %+v, unavailable=%t", missing, unavailable)
	}
	if got := historyOpens.Load(); got != 1 {
		t.Fatalf("history store opened %d times across HTTP reads, want one", got)
	}
}
