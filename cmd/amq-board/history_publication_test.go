package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type historyWriteRefusal struct {
	edge.HistoryViewPersistence
	fail bool
}

func (s *historyWriteRefusal) SaveHistoryView(data []byte) error {
	if s.fail {
		return errors.New("forced view write failure")
	}
	return s.HistoryViewPersistence.SaveHistoryView(data)
}

func TestHistoryPublicationRecordsFailedWriteAndRecovery(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := usagecache.New(filepath.Join(home, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	base := history.(edge.HistoryViewPersistence)
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	previous := boardusage.HistoryViewSnapshot{Schema: boardusage.HistoryViewSchema,
		Merge:      boardusage.HistoryMerge{Buckets: []boardusage.HistoryBucket{}, Stats: boardusage.HistoryMergeStats{Revision: 1}},
		SourceTime: at.Add(-time.Hour), ErrorCodes: []string{}}
	data, err := boardusage.EncodeHistoryView(previous)
	if err != nil {
		t.Fatal(err)
	}
	if err := base.SaveHistoryView(data); err != nil {
		t.Fatal(err)
	}
	store := &historyWriteRefusal{HistoryViewPersistence: base, fail: true}
	source := filepath.Join(home, "transcripts")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	fx := edge.Effects{
		Clock: func() time.Time { return at },
		Command: func(context.Context, edge.Command) edge.CommandReply {
			t.Fatal("history publication started a provider command")
			return edge.CommandReply{}
		},
		Store: root, History: boardusage.NewHistoryDecoder(),
	}
	cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {source}}}
	publisher := &historyPublisher{}
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err == nil || !strings.Contains(err.Error(), "forced view write failure") {
		t.Fatalf("forced view write did not surface its error: %v", err)
	}
	journal, err := store.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	if journal.HistoryPublish == nil || !journal.HistoryPublish.At.Equal(at) || journal.HistoryPublish.ErrorCode != "history_write" {
		t.Fatalf("failed publication was not recorded: %+v", journal.HistoryPublish)
	}
	if journal.History == nil || journal.History.State != "complete" {
		t.Fatalf("recording publication replaced the last pass: %+v", journal.History)
	}
	view, err := loadHistoryView(store)
	if err != nil || view == nil || !view.SourceTime.Equal(previous.SourceTime) {
		t.Fatalf("failed write superseded last good data: %+v, %v", view, err)
	}
	store.fail = false
	at = at.Add(time.Minute)
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	journal, err = store.LoadJournal()
	if err != nil || journal.HistoryPublish == nil || !journal.HistoryPublish.At.Equal(at) || journal.HistoryPublish.ErrorCode != "" {
		t.Fatalf("healthy publication did not clear the prior failed write: %+v, %v", journal.HistoryPublish, err)
	}
}

type countingHistoryStore struct {
	edge.HistoryViewPersistence
	recordLoads  int
	viewSaves    int
	journalSaves int
	failSave     bool
}

func (s *countingHistoryStore) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.recordLoads++
	return s.HistoryViewPersistence.LoadRecord(path)
}

func (s *countingHistoryStore) SaveHistoryView(data []byte) error {
	s.viewSaves++
	if s.failSave {
		return errors.New("forced view write failure")
	}
	return s.HistoryViewPersistence.SaveHistoryView(data)
}

func (s *countingHistoryStore) SaveJournal(j edge.Journal) error {
	s.journalSaves++
	return s.HistoryViewPersistence.SaveJournal(j)
}

// Regression for agent-message-queue-2677: dropping retained HistoryBucket
// slices in historyPublisher must skip redundant record merges when view.json
// matches its published digest, and still detect and repair missing, corrupt,
// or externally replaced view.json when index.Revision and prices are unchanged.
func TestHistoryPublicationVerifiesOnDiskViewWithoutRetainingBuckets(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := usagecache.New(filepath.Join(home, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	base := history.(edge.HistoryViewPersistence)
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	// Seed one history record and index entry directly so revision stays stable.
	recPath := filepath.Join(home, "transcripts", "s1.jsonl")
	rec := usagecache.HistoryRecord{
		Path:        recPath,
		Fingerprint: "fp1",
		File: usagecache.HistoryFile{
			Harness:     "claude",
			Session:     "s1",
			Cwd:         "/work/demo",
			Fingerprint: "fp1",
			Missing:     true,
			Cursor:      usagecache.HistoryCursor{Size: 1, Offset: 1},
		},
		Strings: []string{"s1", "/work/demo", "claude-opus-4-5"},
		Rows: []usagecache.HistoryRow{{
			Hash:   42,
			At:     at.UnixNano(),
			Refs:   [3]uint32{0, 1, 2},
			Prompt: 1000,
			Counts: [5]int64{1000, 100, 0, 0, 0},
		}},
	}
	if err := base.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := base.SaveIndex(usagecache.HistoryIndex{
		Revision: 7,
		Files:    map[string]usagecache.HistoryFile{rec.Path: rec.File},
	}); err != nil {
		t.Fatal(err)
	}

	source := filepath.Join(home, "transcripts")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	store := &countingHistoryStore{HistoryViewPersistence: base}
	fx := edge.Effects{
		Clock: func() time.Time { return at },
		Command: func(context.Context, edge.Command) edge.CommandReply {
			t.Fatal("history publication started a provider command")
			return edge.CommandReply{}
		},
		Store:   root,
		History: boardusage.NewHistoryDecoder(),
	}
	cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {source}}}
	publisher := &historyPublisher{}

	// 1. Initial publish builds and writes view.json (scans records).
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	if store.recordLoads == 0 || store.viewSaves != 1 {
		t.Fatalf("initial publish loads=%d saves=%d", store.recordLoads, store.viewSaves)
	}
	view, err := loadHistoryView(base)
	if err != nil || view == nil || len(view.Merge.Buckets) != 1 || view.Merge.Buckets[0].Counts.In != 1000 {
		t.Fatalf("initial view = %+v, %v", view, err)
	}

	// 2. Second publish with unchanged index/prices skips record rescan even
	// when pass timestamps advance.
	store.recordLoads, store.viewSaves = 0, 0
	at = at.Add(time.Minute)
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	if store.recordLoads != 0 || store.viewSaves != 0 {
		t.Fatalf("unchanged publish loaded %d records and wrote %d views; expected zero", store.recordLoads, store.viewSaves)
	}

	// 3. Externally replaced valid view.json with same revision but wrong buckets
	// must be detected via raw digest and repaired via fresh merge.
	tampered := *view
	tampered.Merge.Buckets = []boardusage.HistoryBucket{}
	tampered.Merge.Stats.Rows = 0
	tamperedBytes, err := boardusage.EncodeHistoryView(tampered)
	if err != nil {
		t.Fatal(err)
	}
	if err := base.SaveHistoryView(tamperedBytes); err != nil {
		t.Fatal(err)
	}
	store.recordLoads, store.viewSaves = 0, 0
	at = at.Add(time.Minute)
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	if store.recordLoads == 0 || store.viewSaves != 1 {
		t.Fatalf("replaced view did not trigger merge/repair: loads=%d saves=%d", store.recordLoads, store.viewSaves)
	}
	repaired, err := loadHistoryView(base)
	if err != nil || repaired == nil || len(repaired.Merge.Buckets) != 1 || repaired.Merge.Buckets[0].Counts.In != 1000 {
		t.Fatalf("replaced view was not repaired: %+v, %v", repaired, err)
	}

	// 4. Corrupt view.json with a failing repair write must not advance cache;
	// the following healthy publish must repair it.
	viewPath := filepath.Join(home, "usage", "history-v1", "view.json")
	if err := os.WriteFile(viewPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	store.failSave = true
	store.recordLoads, store.viewSaves = 0, 0
	at = at.Add(time.Minute)
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err == nil || !strings.Contains(err.Error(), "forced view write failure") {
		t.Fatalf("failed repair did not surface write error: %v", err)
	}
	store.failSave = false
	store.recordLoads, store.viewSaves = 0, 0
	at = at.Add(time.Minute)
	// Previous view.json is still corrupt, so publish surfaces history view invalid while writing the repaired view.
	_ = publisher.publishHistoryView(context.Background(), cfg, fx, store)
	if store.recordLoads == 0 || store.viewSaves != 1 {
		t.Fatalf("corrupt view retry did not merge/save: loads=%d saves=%d", store.recordLoads, store.viewSaves)
	}
	repaired, err = loadHistoryView(base)
	if err != nil || repaired == nil || len(repaired.Merge.Buckets) != 1 || repaired.Merge.Buckets[0].Counts.In != 1000 {
		t.Fatalf("corrupt view was not repaired: %+v, %v", repaired, err)
	}

	// 5. Missing view.json must also be rebuilt even with unchanged revision/prices.
	if err := os.Remove(viewPath); err != nil {
		t.Fatal(err)
	}
	store.recordLoads, store.viewSaves = 0, 0
	at = at.Add(time.Minute)
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	if store.recordLoads == 0 || store.viewSaves != 1 {
		t.Fatalf("missing view was not rebuilt: loads=%d saves=%d", store.recordLoads, store.viewSaves)
	}
	repaired, err = loadHistoryView(base)
	if err != nil || repaired == nil || len(repaired.Merge.Buckets) != 1 || repaired.Merge.Buckets[0].Counts.In != 1000 {
		t.Fatalf("missing view was not rebuilt accurately: %+v, %v", repaired, err)
	}
}

// Regression for agent-message-queue-2677: an unchanged bucket index with a
// new pass code must not decode or rewrite view.json. The journal overlays the
// new metadata while the document retains its bucket-publication SourceTime.
func TestHistoryPublicationMetadataOnlyDoesNotRewriteView(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := usagecache.New(filepath.Join(home, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	store := &metadataOnlyHistoryStore{HistoryStore: history.(*usagecache.HistoryStore)}
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	source := filepath.Join(home, "transcripts")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	fx := edge.Effects{
		Clock: func() time.Time { return at },
		Command: func(context.Context, edge.Command) edge.CommandReply {
			t.Fatal("history publication started a provider command")
			return edge.CommandReply{}
		},
		Store: root, History: boardusage.NewHistoryDecoder(),
	}
	cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {source}}}
	publisher := &historyPublisher{}
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	before, found, err := store.LoadHistoryView()
	if err != nil || !found {
		t.Fatalf("initial view: found=%v err=%v", found, err)
	}
	journal, err := store.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	journal.History.ErrorCodes = []string{"cache_read"}
	if err := store.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}

	store.viewWrites.Store(0)
	store.viewLoads.Store(0)
	at = at.Add(time.Minute)
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	if store.viewWrites.Load() != 0 {
		t.Fatalf("metadata-only publication wrote view.json %d times", store.viewWrites.Load())
	}
	if store.viewLoads.Load() != 0 {
		t.Fatalf("metadata-only publication loaded view.json %d times", store.viewLoads.Load())
	}
	after, found, err := store.LoadHistoryView()
	if err != nil || !found {
		t.Fatalf("metadata-only view: found=%v err=%v", found, err)
	}
	if sha256.Sum256(after) != sha256.Sum256(before) {
		t.Fatal("metadata-only publication changed view.json bytes")
	}
}

// Regression for PR #2318 review finding 1: when another collector/publisher
// holds the history lock, publishHistoryView (both cold and warm fast-path)
// must fail closed with ErrHistoryBusy and leave view.json and journal untouched.
func TestHistoryPublicationBusyLockPreservesViewAndJournal(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := usagecache.New(filepath.Join(home, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	base := history.(edge.HistoryViewPersistence)
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	source := filepath.Join(home, "transcripts")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	store := &countingHistoryStore{HistoryViewPersistence: base}
	fx := edge.Effects{
		Clock: func() time.Time { return at },
		Command: func(context.Context, edge.Command) edge.CommandReply {
			t.Fatal("history publication started a provider command")
			return edge.CommandReply{}
		},
		Store:   root,
		History: boardusage.NewHistoryDecoder(),
	}
	cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {source}}}

	// Seed a valid published view and journal first.
	warm := &historyPublisher{}
	if err := warm.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	beforeView, found, err := base.LoadHistoryView()
	if err != nil || !found {
		t.Fatalf("seeded view missing: found=%v err=%v", found, err)
	}
	beforeJournal, err := base.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}

	release, locked, err := base.TryLock()
	if err != nil || !locked {
		t.Fatalf("TryLock = %v, %v", locked, err)
	}
	defer release()

	for _, tc := range []struct {
		name string
		pub  *historyPublisher
	}{
		{"cold", &historyPublisher{}},
		{"warm", warm},
	} {
		store.recordLoads, store.viewSaves, store.journalSaves = 0, 0, 0
		at = at.Add(time.Minute)
		pubErr := tc.pub.publishHistoryView(context.Background(), cfg, fx, store)
		if !errors.Is(pubErr, boardusage.ErrHistoryBusy) {
			t.Fatalf("%s busy publish err = %v, want ErrHistoryBusy", tc.name, pubErr)
		}
		if store.viewSaves != 0 || store.journalSaves != 0 || store.recordLoads != 0 {
			t.Fatalf("%s busy publish mutated store: loads=%d viewSaves=%d journalSaves=%d",
				tc.name, store.recordLoads, store.viewSaves, store.journalSaves)
		}
		afterView, found, err := base.LoadHistoryView()
		if err != nil || !found || string(afterView) != string(beforeView) {
			t.Fatalf("%s busy publish modified view.json", tc.name)
		}
		afterJournal, err := base.LoadJournal()
		if err != nil || afterJournal.HistoryPublish == nil || !afterJournal.HistoryPublish.At.Equal(beforeJournal.HistoryPublish.At) {
			t.Fatalf("%s busy publish modified journal: got=%+v want=%+v", tc.name, afterJournal.HistoryPublish, beforeJournal.HistoryPublish)
		}
	}
}

type metadataOnlyHistoryStore struct {
	*usagecache.HistoryStore
	viewWrites atomic.Int64
	viewLoads  atomic.Int64
}

func (s *metadataOnlyHistoryStore) SaveHistoryView(data []byte) error {
	s.viewWrites.Add(1)
	return s.HistoryStore.SaveHistoryView(data)
}

func (s *metadataOnlyHistoryStore) SaveHistoryViewStream(write func(io.Writer) error) ([32]byte, error) {
	s.viewWrites.Add(1)
	return s.HistoryStore.SaveHistoryViewStream(write)
}

func (s *metadataOnlyHistoryStore) LoadHistoryView() ([]byte, bool, error) {
	s.viewLoads.Add(1)
	return s.HistoryStore.LoadHistoryView()
}

type journalFailStreamingStore struct {
	*usagecache.HistoryStore
	failJournalLoad bool
}

func (s *journalFailStreamingStore) LoadJournal() (edge.Journal, error) {
	if s.failJournalLoad {
		return edge.Journal{}, errors.New("forced journal read failure")
	}
	return s.HistoryStore.LoadJournal()
}

// Regression test for agent-message-queue-2677 and PR #2342 review finding:
// direct *usagecache.HistoryStore publication exercises HashHistoryView,
// LoadIndexMeta, and SaveHistoryViewStream across revision advances,
// verified-view LoadJournal failures (preserving the last good Pass while
// publishing new buckets and collection_error), and corrupt-view recovery.
func TestHistoryPublicationStreamingStoreVerifiesAndRepairsView(t *testing.T) {
	home := t.TempDir()
	source := t.TempDir()
	sessionPath := filepath.Join(source, "projects", "-work-repo", "session-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(sessionPath), 0o700); err != nil {
		t.Fatal(err)
	}
	line1 := `{"type":"assistant","timestamp":"2026-12-12T10:00:00Z","sessionId":"s1","cwd":"/work/repo","requestId":"req-1","message":{"id":"msg-1","model":"claude-opus-4-6","usage":{"input_tokens":1000,"output_tokens":200}}}` + "\n"
	if err := os.WriteFile(sessionPath, []byte(line1), 0o600); err != nil {
		t.Fatal(err)
	}

	root, err := usagecache.New(home)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	fx := edge.Effects{
		Clock: func() time.Time { return at },
		Command: func(context.Context, edge.Command) edge.CommandReply {
			t.Fatal("history publication started a provider command")
			return edge.CommandReply{}
		},
		Store:   root,
		History: boardusage.NewHistoryDecoder(),
	}
	base, err := historyViewStore(fx)
	if err != nil {
		t.Fatal(err)
	}
	rawStore, ok := base.(*usagecache.HistoryStore)
	if !ok {
		t.Fatalf("expected *usagecache.HistoryStore, got %T", base)
	}
	store := &journalFailStreamingStore{HistoryStore: rawStore}
	cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {source}}}
	pub := &historyPublisher{}

	// 1. Cold publish writes view.json via SaveHistoryViewStream.
	if err := pub.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	firstView, err := loadHistoryView(base)
	if err != nil || firstView == nil || len(firstView.Merge.Buckets) != 1 || firstView.Merge.Buckets[0].Counts.In != 1000 {
		t.Fatalf("first streamed view = %+v, %v", firstView, err)
	}
	if firstView.Pass == nil {
		t.Fatalf("first streamed view missing Pass: %+v", firstView)
	}

	// 2. Append a second turn (revision advances with verified on-disk view).
	line2 := `{"type":"assistant","timestamp":"2026-12-12T10:05:00Z","sessionId":"s1","cwd":"/work/repo","requestId":"req-2","message":{"id":"msg-2","model":"claude-opus-4-6","usage":{"input_tokens":500,"output_tokens":100}}}` + "\n"
	if err := os.WriteFile(sessionPath, []byte(line1+line2), 0o600); err != nil {
		t.Fatal(err)
	}
	at = at.Add(15 * time.Minute)
	if err := pub.publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	secondView, err := loadHistoryView(base)
	if err != nil || secondView == nil || len(secondView.Merge.Buckets) != 1 || secondView.Merge.Buckets[0].Counts.In != 1500 {
		t.Fatalf("updated streamed view = %+v, %v", secondView, err)
	}
	if secondView.Pass == nil {
		t.Fatalf("second streamed view missing Pass: %+v", secondView)
	}
	wantPass := *secondView.Pass

	// 3. Revision advance with hash-verified on-disk view and LoadJournal failure
	// skips decoding the previous view yet must still preserve the last good Pass,
	// publish the new buckets, and record collection_error.
	line3 := `{"type":"assistant","timestamp":"2026-12-12T10:10:00Z","sessionId":"s1","cwd":"/work/repo","requestId":"req-3","message":{"id":"msg-3","model":"claude-opus-4-6","usage":{"input_tokens":250,"output_tokens":50}}}` + "\n"
	if err := os.WriteFile(sessionPath, []byte(line1+line2+line3), 0o600); err != nil {
		t.Fatal(err)
	}
	store.failJournalLoad = true
	at = at.Add(15 * time.Minute)
	if err := pub.publishHistoryView(context.Background(), cfg, fx, store); err == nil || !strings.Contains(err.Error(), "forced journal read failure") {
		t.Fatalf("journal failure publish err = %v, want forced journal read failure", err)
	}
	store.failJournalLoad = false
	afterJournalFail, err := loadHistoryView(base)
	if err != nil || afterJournalFail == nil || len(afterJournalFail.Merge.Buckets) != 1 || afterJournalFail.Merge.Buckets[0].Counts.In != 1750 {
		t.Fatalf("view after journal failure = %+v, %v", afterJournalFail, err)
	}
	if afterJournalFail.Merge.Stats.Revision <= secondView.Merge.Stats.Revision {
		t.Fatalf("revision did not advance: got %d want > %d", afterJournalFail.Merge.Stats.Revision, secondView.Merge.Stats.Revision)
	}
	if afterJournalFail.Pass == nil || !reflect.DeepEqual(*afterJournalFail.Pass, wantPass) {
		t.Fatalf("view after journal failure lost last good Pass: got=%+v want=%+v", afterJournalFail.Pass, wantPass)
	}
	if !slices.Contains(afterJournalFail.ErrorCodes, "collection_error") {
		t.Fatalf("view after journal failure error codes = %v, want collection_error", afterJournalFail.ErrorCodes)
	}

	// 4. Corrupt view.json on disk must still be detected by HashHistoryView mismatch and repaired.
	viewPath := filepath.Join(home, "history-v1", "view.json")
	if err := os.WriteFile(viewPath, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	at = at.Add(15 * time.Minute)
	if err := pub.publishHistoryView(context.Background(), cfg, fx, store); !errors.Is(err, edge.ErrCorrupt) {
		t.Fatalf("corrupt view err = %v, want edge.ErrCorrupt", err)
	}
	repaired, err := loadHistoryView(base)
	if err != nil || repaired == nil || len(repaired.Merge.Buckets) != 1 || repaired.Merge.Buckets[0].Counts.In != 1750 {
		t.Fatalf("repaired streamed view = %+v, %v", repaired, err)
	}
	if !slices.Contains(repaired.ErrorCodes, "history_recovered") {
		t.Fatalf("repaired view error codes = %v, want history_recovered", repaired.ErrorCodes)
	}
}
