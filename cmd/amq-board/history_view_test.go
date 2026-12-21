package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

type historyCostErrorStore struct {
	edge.HistoryViewPersistence
	indexErr, journalErr error
	statErr              error
	journalFailures      int
}

func (s *historyCostErrorStore) LoadIndex() (edge.HistoryIndex, error) {
	if s.indexErr != nil {
		return edge.HistoryIndex{}, s.indexErr
	}
	return edge.HistoryIndex{Files: map[string]edge.HistoryFile{}}, nil
}

func (s *historyCostErrorStore) StatHistoryView() (int64, int64, error) {
	if s.statErr != nil {
		return 0, 0, s.statErr
	}
	return s.HistoryViewPersistence.StatHistoryView()
}

func (s *historyCostErrorStore) LoadJournal() (edge.Journal, error) {
	if s.journalFailures > 0 {
		s.journalFailures--
		return edge.Journal{}, s.journalErr
	}
	return s.HistoryViewPersistence.LoadJournal()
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

type historyViewHTTPTest struct {
	cache    *serveSnapshot
	store    *historyViewReadCounter
	handler  http.Handler
	path     string
	view     boardusage.HistoryViewSnapshot
	clock    *time.Time
	decorate func(board.Model) board.Model
}

func newHistoryViewHTTPTest(t *testing.T, open func(edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error)) *historyViewHTTPTest {
	t.Helper()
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
	diskView := view
	diskView.Pass = nil
	data, err := boardusage.EncodeHistoryView(diskView)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveHistoryView(data); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJournal(edge.Journal{History: view.Pass}); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	cache := &serveSnapshot{store: &facts, now: now, generation: initial.Generation, state: initial, retro: retroSchedulerForFixture(facts),
		history: func() (edge.HistoryViewPersistence, error) { return open(store) }}
	test := &historyViewHTTPTest{cache: cache, store: store, path: filepath.Join(base, "usage", "history-v1", "view.json"), view: view, clock: &clock}
	live := board.Live{Load: func() (board.FileConfig, []string) { return board.DefaultFileConfig(), nil }, Now: now, Ctx: ctx,
		Logf: func(string, ...any) {}, Build: func(ctx context.Context, cfg board.FileConfig) board.Model {
			model := serveBuilder(cache, now, t.Logf, func() { t.Error("unexpected stop") })(ctx, cfg)
			if test.decorate == nil {
				return model
			}
			window := "7d"
			if model.MachineHistory != nil {
				window = model.MachineHistory.Window
			}
			return board.WithMachineHistoryWindow(test.decorate(model), window)
		}, ReadyBytes: cache.ready}
	live.ReadRequests()
	test.handler = live.Handler("token", "host")
	return test
}

func (f *historyViewHTTPTest) advance(d time.Duration) {
	*f.clock = f.clock.Add(d)
}

func (f *historyViewHTTPTest) read(t *testing.T) (*boardusage.HistoryViewSnapshot, bool, string) {
	t.Helper()
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, httptest.NewRequest("GET", "http://host/token/model.json", nil))
	if w.Code != 200 {
		t.Fatalf("model response = %d", w.Code)
	}
	body := w.Body.String()
	for _, raw := range []string{historyPrivateSession, historyPrivateSource} {
		if strings.Contains(body, raw) {
			t.Fatalf("raw history attribution entered HTTP output: %q", raw)
		}
	}
	f.cache.mu.Lock()
	defer f.cache.mu.Unlock()
	return f.cache.historySnapshot, f.cache.historyUnavailable, body
}

func TestServeCostReadErrorsKeepPublishedHistoryView(t *testing.T) {
	for _, test := range []struct {
		name            string
		indexErr        error
		statErr         error
		journalFailures int
		wantHistoryErr  bool
	}{
		{name: "index read", indexErr: errors.New("cost index unavailable")},
		{name: "cost journal read", journalFailures: 1},
		{name: "history view stat", statErr: errors.New("history stat unavailable"), wantHistoryErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var costStore *historyCostErrorStore
			testHTTP := newHistoryViewHTTPTest(t, func(store edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error) {
				costStore = &historyCostErrorStore{HistoryViewPersistence: store, indexErr: test.indexErr,
					journalErr: errors.New("cost journal unavailable"), journalFailures: test.journalFailures}
				return costStore, nil
			})
			if test.statErr != nil {
				_ = testHTTP.cache.load(context.Background(), board.DefaultFileConfig(), t.Logf, func() { t.Error("unexpected stop") })
			}
			if costStore != nil {
				costStore.statErr = test.statErr
			}
			if test.statErr != nil {
				if _, _, err := testHTTP.cache.currentHistoryView(); err == nil {
					t.Fatal("history stat fault was not active")
				}
			}
			testHTTP.advance(time.Minute)
			cfg := board.DefaultFileConfig()
			cfg.Usage.Enabled = true
			var logs strings.Builder
			logf := func(format string, args ...any) { _, _ = fmt.Fprintf(&logs, format+"\n", args...) }
			model := testHTTP.cache.load(context.Background(), cfg, logf, func() { t.Error("unexpected stop") })
			if !strings.Contains(logs.String(), "task cost history unavailable") {
				t.Fatalf("cost read failure was not visible in logs: %s", logs.String())
			}
			if testHTTP.cache.historySnapshot == nil || testHTTP.cache.historyUnavailable != test.wantHistoryErr || model.MachineHistory == nil {
				t.Fatalf("cost error discarded the published history view: snapshot=%+v unavailable=%t model=%+v", testHTTP.cache.historySnapshot, testHTTP.cache.historyUnavailable, model.MachineHistory)
			}
		})
	}
}

func TestServeHistoryViewRefreshesByStampAndKeepsLastGood(t *testing.T) {
	t.Parallel()
	var historyOpens atomic.Int32
	testHTTP := newHistoryViewHTTPTest(t, func(store edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error) {
		historyOpens.Add(1)
		return store, nil
	})
	store := testHTTP.store
	readView := func() (*boardusage.HistoryViewSnapshot, bool, string) { return testHTTP.read(t) }
	view := &testHTTP.view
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
	if _, _, err := store.StatHistoryView(); err != nil {
		t.Fatal(err)
	}
	view.Merge.Stats.Revision++
	view.SourceTime = view.SourceTime.Add(time.Minute)
	diskView := *view
	diskView.Pass = nil
	data, err := boardusage.EncodeHistoryView(diskView)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SaveHistoryView(data); err != nil {
		t.Fatal(err)
	}
	path := testHTTP.path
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

// Regression for PR #2750 review: the watch's steady-state view must not
// change with pass times, while its consumer must project the newer journal
// pass onto the retained view.
func TestHistoryViewIgnoresLegacyPassAndProjectsJournalPass(t *testing.T) {
	started := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	finished := started.Add(2 * time.Second)
	legacy := []byte(`{"schema":1,"merge":{"Buckets":[],"Stats":{"Rows":0}},"pass":{"state":"complete","started_at":"2026-12-09T11:00:00Z","finished_at":"2026-12-09T11:00:01Z"},"source_time":"2026-12-09T12:00:00Z","error_codes":[]}`)
	view, err := boardusage.DecodeHistoryView(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if view.Pass != nil {
		t.Fatalf("legacy pass survived decode: %+v", view.Pass)
	}
	root, err := usagecache.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	history, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	store := history.(edge.HistoryViewPersistence)
	if err := store.SaveHistoryView(legacy); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJournal(edge.Journal{History: &edge.HistoryPass{
		State: "complete", StartedAt: started, FinishedAt: finished,
	}}); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadHistoryView(store)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Pass == nil || !loaded.Pass.StartedAt.Equal(started) || !loaded.Pass.FinishedAt.Equal(finished) {
		t.Fatalf("journal pass not projected: %+v", loaded.Pass)
	}
	if err := store.SaveJournal(edge.Journal{History: &edge.HistoryPass{
		State: "partial", StartedAt: started.Add(time.Minute), FinishedAt: finished.Add(time.Minute),
	}}); err != nil {
		t.Fatal(err)
	}
	loaded, err = loadHistoryView(store)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Pass == nil || loaded.Pass.State != "partial" || !loaded.Pass.FinishedAt.Equal(finished.Add(time.Minute)) {
		t.Fatalf("updated journal pass not projected: %+v", loaded.Pass)
	}
}

func TestServeHistoryOpenRetriesAfterFailure(t *testing.T) {
	t.Parallel()
	opens := 0
	testHTTP := newHistoryViewHTTPTest(t, func(store edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error) {
		opens++
		if opens == 1 {
			return nil, errors.New("transient open failure")
		}
		return store, nil
	})
	first, unavailable, _ := testHTTP.read(t)
	if first != nil || !unavailable {
		t.Fatalf("first failed open produced data: view=%+v unavailable=%t", first, unavailable)
	}
	view, unavailable, _ := testHTTP.read(t)
	if view == nil || view.Merge.Stats.Revision != 42 || unavailable {
		t.Fatalf("open did not recover without a restart: view=%+v unavailable=%t", view, unavailable)
	}
	_, _, _ = testHTTP.read(t)
	if opens != 2 {
		t.Fatalf("history open attempts = %d, want one failed open and one successful open", opens)
	}
}
