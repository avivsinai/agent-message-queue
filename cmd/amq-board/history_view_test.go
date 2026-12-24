package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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
	"github.com/avivsinai/agent-message-queue/internal/thread"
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
	cache := &serveSnapshot{store: &facts, now: now, generation: initial.Generation, retro: retroSchedulerForFixture(facts),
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

// Field defect agent-message-queue-0lcg: the first load of an old snapshot had
// no verified model to keep, and its saved history stopped serve with a panic.
// Its review found that a model without the snapshot's facts then showed the
// history as fresh and gave this project's cost to other projects.
func TestServeFirstLoadKeepsHistoryAgeAndProject(t *testing.T) {
	for _, test := range []struct {
		name    string
		damaged bool
	}{
		{name: "old snapshot"},
		{name: "old snapshot with damaged message evidence", damaged: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			testHTTP := newHistoryViewHTTPTest(t, func(store edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error) {
				return store, nil
			})
			store := testHTTP.cache.store
			initial, err := store.ReadContext(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			published := initial.PublishedAt.Truncate(time.Second)
			view := testHTTP.view
			view.Pass, view.SourceTime, view.Merge.Buckets[0].Time = nil, published, published.Add(-time.Hour)
			data, err := boardusage.EncodeHistoryView(view)
			if err != nil {
				t.Fatal(err)
			}
			if err := testHTTP.store.SaveHistoryView(data); err != nil {
				t.Fatal(err)
			}
			entry := thread.Entry{ID: "request", Thread: "review", From: "worker", To: []string{"user"}, Kind: "review_request",
				Subject: "Review work", Body: "Review the change.", Created: published.Format(time.RFC3339Nano)}
			raw, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(raw))
			if _, err = store.PublishPass(t.Context(), board.Acquisition{ProjectID: initial.ProjectID,
				Input:    board.Input{Now: published, Dir: historyPrivateSource, Config: board.DefaultConfig()},
				Messages: []board.Message{board.MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, digest)}, Evidence: [][]byte{raw},
			}, initial, testHTTP.cache.now); err != nil {
				t.Fatal(err)
			}
			if test.damaged {
				if err := os.WriteFile(filepath.Join(store.Dir, "evidence", digest+".json"), []byte("replacement"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			*testHTTP.clock = published.Add(72 * time.Hour)
			_, unavailable, body := testHTTP.read(t)
			var model board.Model
			if err := json.Unmarshal([]byte(body), &model); err != nil {
				t.Fatal(err)
			}
			history := model.MachineHistory
			if unavailable || !model.Stale || hasDegradedBoardSource(model) != test.damaged || history == nil {
				t.Fatalf("first load: unavailable=%t stale=%t sources=%+v history=%+v", unavailable, model.Stale, model.Sources, history)
			}
			if !history.Stale || history.PublishedAgeSeconds == nil || *history.PublishedAgeSeconds != 72*60*60 {
				t.Errorf("history age: stale=%t age=%v, want stale at 72 h", history.Stale, history.PublishedAgeSeconds)
			}
			if !history.ProjectNotOnTeam.Recorded || history.OtherOnMachine.Usage.Recorded {
				t.Errorf("this project = %+v, other = %+v", history.ProjectNotOnTeam, history.OtherOnMachine)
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
	first, unavailable, body := readView()
	if first == nil || first.Merge.Stats.Revision != 42 || !first.Merge.Stats.Pending || !first.Merge.Stats.Full || unavailable || store.reads.Load() != 1 {
		t.Fatalf("first valid view = %+v, unavailable=%t reads=%d", first, unavailable, store.reads.Load())
	}
	if first.Pass != nil {
		t.Fatalf("cached view snapshot carried a journal pass: %+v", first.Pass)
	}
	var payload struct {
		MachineHistory *board.MachineHistory `json:"machine_history"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil || payload.MachineHistory == nil || payload.MachineHistory.Pass.State != "partial" {
		t.Fatalf("availability was lost from served response: err=%v body=%s", err, body)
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

// Legacy embedded pass metadata is ignored during decode and loadHistoryView
// never joins the journal; serve owns the journal join and advances the served
// history window to a healthy newer publication.
func TestHistoryViewIgnoresLegacyPassAndProjectsJournalPass(t *testing.T) {
	t.Parallel()
	docTime := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	started := docTime.Add(time.Hour)
	finished := started.Add(2 * time.Second)
	publishedAt := finished.Add(5 * time.Minute)
	legacy := []byte(`{"schema":1,"merge":{"Buckets":[],"Stats":{"Rows":0}},"pass":{"state":"partial","started_at":"2026-12-09T11:00:00Z","finished_at":"2026-12-09T11:00:01Z"},"source_time":"2026-12-09T12:00:00Z","error_codes":[]}`)
	view, err := boardusage.DecodeHistoryView(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if view.Pass != nil || !view.HasLegacyPass {
		t.Fatalf("legacy decode = Pass:%+v HasLegacyPass:%t, want nil and true", view.Pass, view.HasLegacyPass)
	}
	testHTTP := newHistoryViewHTTPTest(t, func(store edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error) {
		return store, nil
	})
	if err := testHTTP.store.SaveHistoryView(legacy); err != nil {
		t.Fatal(err)
	}
	if err := testHTTP.store.SaveJournal(edge.Journal{
		History:        &edge.HistoryPass{State: "complete", StartedAt: started, FinishedAt: finished},
		HistoryPublish: &edge.HistoryPublishAttempt{At: publishedAt},
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadHistoryView(testHTTP.store)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Pass != nil {
		t.Fatalf("loadHistoryView joined the journal: %+v", loaded.Pass)
	}
	*testHTTP.clock = publishedAt
	served := readPublishedMachineHistory(t, testHTTP)
	if served.Pass.State != "complete" || served.Pass.StartedAt == nil || !served.Pass.StartedAt.Equal(started) || served.Pass.FinishedAt == nil || !served.Pass.FinishedAt.Equal(finished) {
		t.Fatalf("served legacy view did not project journal pass: %+v", served.Pass)
	}
	if served.To == nil || !served.To.Equal(publishedAt) || served.SourceTime == nil || !served.SourceTime.Equal(publishedAt) {
		t.Fatalf("healthy publication did not advance served window: to=%v source_time=%v want %v", served.To, served.SourceTime, publishedAt)
	}
}

// Regression for PR #2828 post-merge review finding 2: when only the journal
// read fails, serve keeps the last good pass and publication together on the
// valid document while still setting the failure flag; a failed document read
// still drops the window anchor back to the document time.
func TestServeHistoryJournalReadFailureKeepsLastGoodPassAndPublication(t *testing.T) {
	t.Parallel()
	var faultStore *historyCostErrorStore
	testHTTP := newHistoryViewHTTPTest(t, func(store edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error) {
		faultStore = &historyCostErrorStore{
			HistoryViewPersistence: store,
			journalErr:             errors.New("forced journal read failure"),
		}
		return faultStore, nil
	})
	docTime := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	pubTime := docTime.Add(10 * time.Hour)
	if err := testHTTP.store.SaveJournal(edge.Journal{
		History:        &edge.HistoryPass{State: "complete", StartedAt: pubTime.Add(-time.Second), FinishedAt: pubTime},
		HistoryPublish: &edge.HistoryPublishAttempt{At: pubTime},
	}); err != nil {
		t.Fatal(err)
	}
	*testHTTP.clock = pubTime
	before := readPublishedMachineHistory(t, testHTTP)
	if before.Stale || before.To == nil || !before.To.Equal(pubTime) || before.PublishedAgeSeconds == nil || *before.PublishedAgeSeconds != 0 || before.Pass.State != "complete" || before.Pass.FinishedAt == nil || !before.Pass.FinishedAt.Equal(pubTime) {
		t.Fatalf("healthy idle state = %+v", before)
	}

	// Only the journal read fails at 22:01; view.json stays valid.
	*testHTTP.clock = pubTime.Add(time.Minute)
	faultStore.journalFailures = 1
	afterJournalFail := readPublishedMachineHistory(t, testHTTP)
	if afterJournalFail.To == nil || !afterJournalFail.To.Equal(pubTime) {
		t.Fatalf("journal read failure moved window end to %v, want %v", afterJournalFail.To, pubTime)
	}
	if afterJournalFail.PublishedAgeSeconds == nil || *afterJournalFail.PublishedAgeSeconds != 60 {
		t.Fatalf("journal read failure age = %v, want 60s", afterJournalFail.PublishedAgeSeconds)
	}
	if afterJournalFail.Pass.State != "complete" || afterJournalFail.Pass.FinishedAt == nil || !afterJournalFail.Pass.FinishedAt.Equal(pubTime) {
		t.Fatalf("journal read failure dropped last good pass: %+v", afterJournalFail.Pass)
	}
	if !afterJournalFail.Stale || afterJournalFail.PublicationErrorCode != "cache_read" || !testHTTP.cache.historyUnavailable {
		t.Fatalf("journal read failure did not set failure flag: stale=%t code=%q unavailable=%t", afterJournalFail.Stale, afterJournalFail.PublicationErrorCode, testHTTP.cache.historyUnavailable)
	}

	// Retain a failed document write attempt (history_write), then fail the
	// journal read again: the retained publication attempt time and error code
	// must survive the failure flag instead of being overwritten by cache_read
	// and the document time.
	writeFailTime := pubTime.Add(90 * time.Second)
	if err := testHTTP.store.SaveJournal(edge.Journal{
		History:        &edge.HistoryPass{State: "complete", StartedAt: pubTime.Add(-time.Second), FinishedAt: pubTime},
		HistoryPublish: &edge.HistoryPublishAttempt{At: writeFailTime, ErrorCode: "history_write"},
	}); err != nil {
		t.Fatal(err)
	}
	*testHTTP.clock = writeFailTime
	afterWriteFail := readPublishedMachineHistory(t, testHTTP)
	if !afterWriteFail.Stale || afterWriteFail.PublicationErrorCode != "history_write" || afterWriteFail.PublishedAt == nil || !afterWriteFail.PublishedAt.Equal(writeFailTime) {
		t.Fatalf("retained write failure = stale:%t code:%q at:%v", afterWriteFail.Stale, afterWriteFail.PublicationErrorCode, afterWriteFail.PublishedAt)
	}
	*testHTTP.clock = writeFailTime.Add(time.Minute)
	faultStore.journalFailures = 1
	afterWriteThenJournalFail := readPublishedMachineHistory(t, testHTTP)
	if !afterWriteThenJournalFail.Stale || afterWriteThenJournalFail.PublicationErrorCode != "history_write" || afterWriteThenJournalFail.PublishedAt == nil || !afterWriteThenJournalFail.PublishedAt.Equal(writeFailTime) {
		t.Fatalf("journal read failure overwrote retained publication: stale=%t code=%q at=%v want code=history_write at=%v", afterWriteThenJournalFail.Stale, afterWriteThenJournalFail.PublicationErrorCode, afterWriteThenJournalFail.PublishedAt, writeFailTime)
	}

	// Now corrupt the document itself while a newer journal exists: the window
	// stays anchored at the last verified healthy publication (pubTime), not
	// reverted to docTime and not advanced to the newer unverified journal time.
	newerUnverified := writeFailTime.Add(2 * time.Minute)
	if err := testHTTP.store.SaveJournal(edge.Journal{
		History:        &edge.HistoryPass{State: "complete", StartedAt: pubTime.Add(-time.Second), FinishedAt: pubTime},
		HistoryPublish: &edge.HistoryPublishAttempt{At: newerUnverified},
	}); err != nil {
		t.Fatal(err)
	}
	*testHTTP.clock = newerUnverified
	if err := os.WriteFile(testHTTP.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(testHTTP.path, when, when); err != nil {
		t.Fatal(err)
	}
	afterDocFail := readPublishedMachineHistory(t, testHTTP)
	if afterDocFail.To == nil || !afterDocFail.To.Equal(pubTime) {
		t.Fatalf("document read failure moved window to %v, want last verified %v", afterDocFail.To, pubTime)
	}
	wantVerifiedAge := int64(newerUnverified.Sub(pubTime) / time.Second)
	if afterDocFail.PublishedAgeSeconds == nil || *afterDocFail.PublishedAgeSeconds != wantVerifiedAge {
		t.Fatalf("document read failure age = %v, want %ds", afterDocFail.PublishedAgeSeconds, wantVerifiedAge)
	}
	if !afterDocFail.Stale || afterDocFail.PublicationErrorCode != "cache_read" {
		t.Fatalf("document read failure flags: stale=%t code=%q", afterDocFail.Stale, afterDocFail.PublicationErrorCode)
	}
}

// Regression for PR #2832 second review finding 1: after idle passes leave
// view.json unchanged, a failed document write or corrupt document read must
// keep the 5h window anchored at the last verified healthy publication instead
// of showing hours-old usage as "Last 5 h".
func TestServeHistoryIdleFailureKeepsVerifiedWindow(t *testing.T) {
	t.Parallel()
	usageTime := time.Date(2026, 12, 9, 11, 30, 0, 0, time.UTC)
	docTime := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	verifiedAt := time.Date(2026, 12, 9, 22, 10, 0, 0, time.UTC)
	read5h := func(t *testing.T, testHTTP *historyViewHTTPTest) board.MachineHistory {
		t.Helper()
		w := httptest.NewRecorder()
		testHTTP.handler.ServeHTTP(w, httptest.NewRequest("GET", "http://host/token/model.json?history_window=5h", nil))
		if w.Code != 200 {
			t.Fatalf("model response = %d", w.Code)
		}
		var body struct {
			History *board.MachineHistory `json:"machine_history"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.History == nil {
			t.Fatalf("decode 5h history: err=%v body=%s", err, w.Body.String())
		}
		return *body.History
	}
	setupIdle := func(t *testing.T) *historyViewHTTPTest {
		t.Helper()
		testHTTP := newHistoryViewHTTPTest(t, func(store edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error) {
			return store, nil
		})
		doc := boardusage.HistoryViewSnapshot{
			Schema:     boardusage.HistoryViewSchema,
			SourceTime: docTime,
			Merge: boardusage.HistoryMerge{
				Stats: boardusage.HistoryMergeStats{Revision: 1, Rows: 1},
				Buckets: []boardusage.HistoryBucket{{
					Time:    usageTime,
					Model:   "demo",
					Harness: "pi",
					Counts:  boardusage.Counts{In: 120},
				}},
			},
		}
		data, err := boardusage.EncodeHistoryView(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := testHTTP.store.SaveHistoryView(data); err != nil {
			t.Fatal(err)
		}
		if err := testHTTP.store.SaveJournal(edge.Journal{
			History:        &edge.HistoryPass{State: "complete", StartedAt: verifiedAt.Add(-time.Second), FinishedAt: verifiedAt},
			HistoryPublish: &edge.HistoryPublishAttempt{At: verifiedAt},
		}); err != nil {
			t.Fatal(err)
		}
		*testHTTP.clock = verifiedAt
		idle := read5h(t, testHTTP)
		if idle.Stale || idle.To == nil || !idle.To.Equal(verifiedAt) || idle.TokenTotal != nil {
			t.Fatalf("healthy idle 5h state = %+v, want window end %v and nil TokenTotal", idle, verifiedAt)
		}
		return testHTTP
	}

	t.Run("failed document write at 22:20 keeps 22:10 window", func(t *testing.T) {
		testHTTP := setupIdle(t)
		failAt := verifiedAt.Add(10 * time.Minute)
		if err := testHTTP.store.SaveJournal(edge.Journal{
			History:        &edge.HistoryPass{State: "complete", StartedAt: verifiedAt.Add(-time.Second), FinishedAt: verifiedAt},
			HistoryPublish: &edge.HistoryPublishAttempt{At: failAt, ErrorCode: "history_write"},
		}); err != nil {
			t.Fatal(err)
		}
		*testHTTP.clock = failAt
		got := read5h(t, testHTTP)
		if !got.Stale || got.PublicationErrorCode != "history_write" {
			t.Fatalf("write failure status = stale:%t code:%q", got.Stale, got.PublicationErrorCode)
		}
		if got.To == nil || !got.To.Equal(verifiedAt) {
			t.Fatalf("write failure window end = %v, want %v", got.To, verifiedAt)
		}
		if got.TokenTotal != nil {
			t.Fatalf("write failure resurrected old usage in 5h window: %+v", got.TokenTotal)
		}
		if got.PublishedAgeSeconds == nil || *got.PublishedAgeSeconds != 600 {
			t.Fatalf("write failure age = %v, want 600s", got.PublishedAgeSeconds)
		}
		if got.PublishedAt == nil || !got.PublishedAt.Equal(failAt) {
			t.Fatalf("write failure attempt time = %v, want %v", got.PublishedAt, failAt)
		}
	})

	t.Run("corrupt document at 22:11 keeps 22:10 window", func(t *testing.T) {
		testHTTP := setupIdle(t)
		corruptAt := verifiedAt.Add(time.Minute)
		*testHTTP.clock = corruptAt
		if err := os.WriteFile(testHTTP.path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(2 * time.Second)
		if err := os.Chtimes(testHTTP.path, when, when); err != nil {
			t.Fatal(err)
		}
		got := read5h(t, testHTTP)
		if !got.Stale || got.PublicationErrorCode != "cache_read" {
			t.Fatalf("corrupt document status = stale:%t code:%q", got.Stale, got.PublicationErrorCode)
		}
		if got.To == nil || !got.To.Equal(verifiedAt) {
			t.Fatalf("corrupt document window end = %v, want %v", got.To, verifiedAt)
		}
		if got.TokenTotal != nil {
			t.Fatalf("corrupt document resurrected old usage in 5h window: %+v", got.TokenTotal)
		}
		if got.PublishedAgeSeconds == nil || *got.PublishedAgeSeconds != 60 {
			t.Fatalf("corrupt document age = %v, want 60s", got.PublishedAgeSeconds)
		}
	})

	t.Run("journal without publish attempt then failed write keeps 22:10 window", func(t *testing.T) {
		testHTTP := setupIdle(t)
		noAttemptAt := verifiedAt.Add(time.Minute)
		if err := testHTTP.store.SaveJournal(edge.Journal{
			History: &edge.HistoryPass{State: "complete", StartedAt: noAttemptAt.Add(-time.Second), FinishedAt: noAttemptAt},
		}); err != nil {
			t.Fatal(err)
		}
		*testHTTP.clock = noAttemptAt
		mid := read5h(t, testHTTP)
		if mid.To == nil || !mid.To.Equal(verifiedAt) {
			t.Fatalf("journal without publish attempt window end = %v, want %v", mid.To, verifiedAt)
		}
		if mid.TokenTotal != nil {
			t.Fatalf("journal without publish attempt resurrected old usage in 5h window: %+v", mid.TokenTotal)
		}

		failAt := verifiedAt.Add(10 * time.Minute)
		if err := testHTTP.store.SaveJournal(edge.Journal{
			History:        &edge.HistoryPass{State: "complete", StartedAt: noAttemptAt.Add(-time.Second), FinishedAt: noAttemptAt},
			HistoryPublish: &edge.HistoryPublishAttempt{At: failAt, ErrorCode: "history_write"},
		}); err != nil {
			t.Fatal(err)
		}
		*testHTTP.clock = failAt
		afterFail := read5h(t, testHTTP)
		if !afterFail.Stale || afterFail.PublicationErrorCode != "history_write" {
			t.Fatalf("write failure after missing attempt status = stale:%t code:%q", afterFail.Stale, afterFail.PublicationErrorCode)
		}
		if afterFail.To == nil || !afterFail.To.Equal(verifiedAt) {
			t.Fatalf("write failure after missing attempt window end = %v, want %v", afterFail.To, verifiedAt)
		}
		if afterFail.TokenTotal != nil {
			t.Fatalf("write failure after missing attempt resurrected old usage in 5h window: %+v", afterFail.TokenTotal)
		}
		if afterFail.PublishedAgeSeconds == nil || *afterFail.PublishedAgeSeconds != 600 {
			t.Fatalf("write failure after missing attempt age = %v, want 600s", afterFail.PublishedAgeSeconds)
		}
	})

	t.Run("cold start after consecutive failed writes keeps 22:10 window", func(t *testing.T) {
		// Write view.json and run healthy -> fail #1 -> fail #2 through
		// recordHistoryPublishAttempt before serve reads the store for the
		// first time.
		testHTTP := newHistoryViewHTTPTest(t, func(store edge.HistoryViewPersistence) (edge.HistoryViewPersistence, error) {
			return store, nil
		})
		doc := boardusage.HistoryViewSnapshot{
			Schema:     boardusage.HistoryViewSchema,
			SourceTime: docTime,
			Merge: boardusage.HistoryMerge{
				Stats: boardusage.HistoryMergeStats{Revision: 1, Rows: 1},
				Buckets: []boardusage.HistoryBucket{{
					Time:    usageTime,
					Model:   "demo",
					Harness: "pi",
					Counts:  boardusage.Counts{In: 120},
				}},
			},
		}
		data, err := boardusage.EncodeHistoryView(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := testHTTP.store.SaveHistoryView(data); err != nil {
			t.Fatal(err)
		}
		baseJournal := edge.Journal{
			History: &edge.HistoryPass{State: "complete", StartedAt: verifiedAt.Add(-time.Second), FinishedAt: verifiedAt},
		}
		if err := recordHistoryPublishAttempt(testHTTP.store, baseJournal, nil, verifiedAt, nil); err != nil {
			t.Fatal(err)
		}
		fail1At := verifiedAt.Add(10 * time.Minute)
		journalAfterHealthy, err := testHTTP.store.LoadJournal()
		if err != nil {
			t.Fatal(err)
		}
		if err := recordHistoryPublishAttempt(testHTTP.store, journalAfterHealthy, nil, fail1At, errors.New("disk full")); err != nil {
			t.Fatal(err)
		}
		fail2At := verifiedAt.Add(20 * time.Minute)
		journalAfterFail1, err := testHTTP.store.LoadJournal()
		if err != nil {
			t.Fatal(err)
		}
		if err := recordHistoryPublishAttempt(testHTTP.store, journalAfterFail1, nil, fail2At, errors.New("disk full")); err != nil {
			t.Fatal(err)
		}
		// First serve read happens after both failed passes (cold start).
		*testHTTP.clock = fail2At
		got := read5h(t, testHTTP)
		if !got.Stale || got.PublicationErrorCode != "history_write" {
			t.Fatalf("cold-start failed writes status = stale:%t code:%q", got.Stale, got.PublicationErrorCode)
		}
		if got.To == nil || !got.To.Equal(verifiedAt) {
			t.Fatalf("cold-start failed writes window end = %v, want %v", got.To, verifiedAt)
		}
		if got.TokenTotal != nil {
			t.Fatalf("cold-start failed writes resurrected old usage in 5h window: %+v", got.TokenTotal)
		}
		if got.PublishedAt == nil || !got.PublishedAt.Equal(fail2At) {
			t.Fatalf("cold-start failed writes attempt time = %v, want %v", got.PublishedAt, fail2At)
		}
		if got.PublishedAgeSeconds == nil || *got.PublishedAgeSeconds != 1200 {
			t.Fatalf("cold-start failed writes age = %v, want 1200s", got.PublishedAgeSeconds)
		}
	})

	t.Run("healthy publication after clock correction steps back without mutating cached snapshot", func(t *testing.T) {
		testHTTP := setupIdle(t)
		correctedAt := docTime.Add(4 * time.Hour) // 16:00 UTC: earlier than 22:10, 5h window [11:00, 16:00] includes 11:30 usage
		if err := testHTTP.store.SaveJournal(edge.Journal{
			History:        &edge.HistoryPass{State: "complete", StartedAt: correctedAt.Add(-time.Second), FinishedAt: correctedAt},
			HistoryPublish: &edge.HistoryPublishAttempt{At: correctedAt},
		}); err != nil {
			t.Fatal(err)
		}
		*testHTTP.clock = correctedAt
		got := read5h(t, testHTTP)
		if got.Stale || got.PublicationErrorCode != "" {
			t.Fatalf("clock-corrected healthy status = stale:%t code:%q", got.Stale, got.PublicationErrorCode)
		}
		if got.To == nil || !got.To.Equal(correctedAt) {
			t.Fatalf("clock-corrected window end = %v, want %v", got.To, correctedAt)
		}
		if got.TokenTotal == nil || got.TokenTotal.Total != 120 {
			t.Fatalf("clock-corrected 5h TokenTotal = %+v, want Total=120", got.TokenTotal)
		}
	})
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
