package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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
	started := at.Add(-90 * time.Second)
	publisher := &historyPublisher{started: started}
	if err := publisher.publishHistoryView(context.Background(), cfg, fx, store); err == nil || !strings.Contains(err.Error(), "forced view write failure") {
		t.Fatalf("forced view write did not surface its error: %v", err)
	}
	journal, err := store.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	// Review of #2992: an attempt dated after a slow usage read made the next
	// child skip its turn.
	if len(journal.Attempts) != 1 || !journal.Attempts[0].ReservedAt.Equal(started) {
		t.Fatalf("attempts = %+v, want one dated at the start of the child", journal.Attempts)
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
	if publisher.merger != nil {
		t.Fatal("failed write retained an unverified merge")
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

type historySpliceCountStore struct {
	*usagecache.HistoryStore
	spliceWrites int
	opened       int
	viewLoads    int
	recordLoads  int
	// alternateSource exposes different verified bytes through OpenHistoryView,
	// as an external replacement between hashing and opening could.
	alternateSource *usagecache.HistoryStore
}

func (s *historySpliceCountStore) SetAlternateSource(other *usagecache.HistoryStore) {
	s.alternateSource = other
	s.spliceWrites, s.opened = 0, 0
}

func (s *historySpliceCountStore) LoadHistoryView() ([]byte, bool, error) {
	s.viewLoads++
	return s.HistoryStore.LoadHistoryView()
}

func (s *historySpliceCountStore) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.recordLoads++
	return s.HistoryStore.LoadRecord(path)
}

func (s *historySpliceCountStore) OpenHistoryView() (io.ReadCloser, error) {
	s.opened++
	if s.alternateSource != nil {
		return s.alternateSource.OpenHistoryView()
	}
	return s.HistoryStore.OpenHistoryView()
}

func (s *historySpliceCountStore) HashHistoryView() ([32]byte, bool, error) {
	return s.HistoryStore.HashHistoryView()
}

func (s *historySpliceCountStore) LoadIndexMeta() (edge.HistoryIndex, error) {
	return s.HistoryStore.LoadIndexMeta()
}

func (s *historySpliceCountStore) SaveHistoryViewStream(write func(io.Writer) error) ([32]byte, error) {
	before := s.opened
	hash, err := s.HistoryStore.SaveHistoryViewStream(write)
	if err == nil && s.opened > before {
		s.spliceWrites++
	}
	return hash, err
}

type countingHistoryStore struct {
	edge.HistoryViewPersistence
	recordLoads  int
	viewReads    int
	viewSaves    int
	journalSaves int
	failSave     bool
}

func (s *countingHistoryStore) LoadHistoryView() ([]byte, bool, error) {
	data, found, err := s.HistoryViewPersistence.LoadHistoryView()
	if err == nil && found {
		s.viewReads++
	}
	return data, found, err
}

// historyByteStore deliberately exposes only HistoryViewPersistence. The real
// store beneath it still supports streaming; the publisher must not assume it.
type historyByteStore struct {
	edge.HistoryViewPersistence
	viewSaves int
}

func (s *historyByteStore) SaveHistoryView(data []byte) error {
	s.viewSaves++
	return s.HistoryViewPersistence.SaveHistoryView(data)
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

func (s *countingHistoryStore) LoadMergeState() ([]byte, bool) {
	return s.HistoryViewPersistence.(historyStateStore).LoadMergeState()
}

func (s *countingHistoryStore) SaveMergeState(write func(io.Writer) error) error {
	return s.HistoryViewPersistence.(historyStateStore).SaveMergeState(write)
}

func (s *countingHistoryStore) SaveJournal(j edge.Journal) error {
	s.journalSaves++
	return s.HistoryViewPersistence.SaveJournal(j)
}

// Regression for agent-message-queue-2677: a pass must skip redundant record
// merges when view.json matches the digest the last pass saved, and still
// detect and repair missing, corrupt, or externally replaced view.json when
// index.Revision and prices are unchanged.
func TestHistoryPublicationVerifiesOnDiskView(t *testing.T) {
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

	// 1. Initial publish builds and writes view.json (scans records).
	if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	if store.recordLoads == 0 || store.viewSaves != 1 {
		t.Fatalf("initial publish loads=%d saves=%d", store.recordLoads, store.viewSaves)
	}
	view, err := loadHistoryView(base)
	if err != nil || view == nil || len(view.Merge.Buckets) != 1 || view.Merge.Buckets[0].Counts.In != 1000 {
		t.Fatalf("initial view = %+v, %v", view, err)
	}

	// 2. Second publish with unchanged index/prices skips the record rescan.
	store.recordLoads, store.viewReads, store.viewSaves = 0, 0, 0
	at = at.Add(time.Minute)
	if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	if store.recordLoads != 0 || store.viewReads != 1 || store.viewSaves != 0 {
		t.Fatalf("unchanged byte-store publish did work: records=%d reads=%d saves=%d; want one compare read", store.recordLoads, store.viewReads, store.viewSaves)
	}

	// 3. Externally replaced valid view.json with same revision but wrong buckets
	// must be detected via raw digest and repaired via fresh merge.
	tampered := *view
	tampered.Pass = nil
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
	if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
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
	if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err == nil || !strings.Contains(err.Error(), "forced view write failure") {
		t.Fatalf("failed repair did not surface write error: %v", err)
	}
	store.failSave = false
	store.recordLoads, store.viewSaves = 0, 0
	at = at.Add(time.Minute)
	// Previous view.json is still corrupt, so publish surfaces history view invalid while writing the repaired view.
	_ = (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store)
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
	if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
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

// TestHistoryPublicationReusesTheVerifiedView protects how a pass builds on
// the view and the state the last one saved. Rows come from reviews of the
// incremental merge.
func TestHistoryPublicationReusesTheVerifiedView(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	record := func(path, session string, hashes int) usagecache.HistoryRecord {
		rec := usagecache.HistoryRecord{Path: path, Fingerprint: "fp1",
			File: usagecache.HistoryFile{Harness: "claude", Session: session, Cwd: "/work/demo", Fingerprint: "fp1", Missing: true,
				Cursor: usagecache.HistoryCursor{Size: 1, Offset: 1}},
			Strings: []string{session, "/work/demo", "claude-opus-4-5"}}
		for i := 1; i <= hashes; i++ {
			rec.Rows = append(rec.Rows, usagecache.HistoryRow{Hash: uint64(i), At: at.UnixNano() + int64(i), Line: int64(i),
				Refs: [3]uint32{0, 1, 2}, Prompt: 10, Counts: [5]int64{10, 1, 0, 0, 0}})
		}
		return rec
	}
	cases := []struct {
		name    string
		records []usagecache.HistoryRecord
		// restart loses the saved state, so the measured pass starts with an
		// up-to-date view and no state for it.
		restart bool
		// idle separates the warm and changed publishes. Decoded metadata must
		// retain enough state for the following incremental splice.
		idle        bool
		changed     bool
		staleDigest bool
	}{
		// A pass without state whose merge equals the view on disk must treat
		// that view as verified, so the next pass reads no record.
		{name: "restart with an up-to-date view", restart: true,
			records: []usagecache.HistoryRecord{record("/work/s1.jsonl", "s1", 3)}},
		// PR #2750 review: a decoded idle view has no serialized bucket count,
		// but the next changed pass must still splice instead of recovering.
		{name: "idle pass before incremental splice", idle: true, changed: true,
			records: []usagecache.HistoryRecord{record("/work/a.jsonl", "a", 3), record("/work/b.jsonl", "b", 3)}},
		// PR #2750 review: preparing a delta for a store without streaming/open
		// capabilities must still publish a complete view through SaveHistoryView.
		{name: "byte-only store after incremental preparation", changed: true,
			records: []usagecache.HistoryRecord{record("/work/a.jsonl", "a", 3), record("/work/b.jsonl", "b", 3)}},
		// PR #2750 review: a source different from the verified digest must be
		// refused, then recovered through a byte-equivalent full publication.
		{name: "digest mismatch falls back to full write", idle: true, changed: true, staleDigest: true,
			records: []usagecache.HistoryRecord{record("/work/a.jsonl", "a", 3), record("/work/b.jsonl", "b", 3)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			at := at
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
			files := map[string]usagecache.HistoryFile{}
			for _, rec := range tc.records {
				if err := base.SaveRecord(rec); err != nil {
					t.Fatal(err)
				}
				files[rec.Path] = rec.File
			}
			if err := base.SaveIndex(usagecache.HistoryIndex{Revision: 7, Files: files}); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(home, "transcripts")
			if err := os.MkdirAll(source, 0o700); err != nil {
				t.Fatal(err)
			}
			var store *countingHistoryStore
			var streamStore *historySpliceCountStore
			var byteStore *historyByteStore
			var publishStore edge.HistoryViewPersistence
			if tc.idle {
				streamStore = &historySpliceCountStore{HistoryStore: base.(*usagecache.HistoryStore)}
				publishStore = streamStore
			} else if tc.changed {
				byteStore = &historyByteStore{HistoryViewPersistence: base}
				publishStore = byteStore
			} else {
				store = &countingHistoryStore{HistoryViewPersistence: base}
				publishStore = store
			}
			fx := edge.Effects{Clock: func() time.Time { return at }, Store: root, History: boardusage.NewHistoryDecoder(),
				Command: func(context.Context, edge.Command) edge.CommandReply {
					t.Fatal("history publication started a provider command")
					return edge.CommandReply{}
				}}
			cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {source}}}
			if tc.restart {
				if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, publishStore); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(home, "usage", "history-v1", "merge.state")); err != nil {
					t.Fatal(err)
				}
				store.viewSaves = 0
			}
			first := &historyPublisher{}
			if err := first.publishHistoryView(context.Background(), cfg, fx, publishStore); err != nil {
				t.Fatal(err)
			}
			if tc.idle {
				if diskHash, found, err := streamStore.HashHistoryView(); err != nil || !found || diskHash != first.lastRawHash {
					t.Fatalf("published/disk hash mismatch: found=%t err=%v", found, err)
				}
				// Prime a verified unchanged-index view before the idle pass.
				at = at.Add(time.Hour)
				if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, publishStore); err != nil {
					t.Fatal(err)
				}
				before, found, err := base.LoadHistoryView()
				if err != nil || !found {
					t.Fatalf("first view: found=%v err=%v", found, err)
				}
				at = at.Add(time.Hour)
				streamStore.viewLoads = 0
				if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, publishStore); err != nil {
					t.Fatal(err)
				}
				after, found, err := base.LoadHistoryView()
				if err != nil || !found || !bytes.Equal(before, after) {
					t.Fatalf("idle publication rewrote the view: found=%v equal=%v err=%v", found, bytes.Equal(before, after), err)
				}
				projected, err := loadHistoryView(base)
				if err != nil {
					t.Fatal(err)
				}
				journal, err := base.LoadJournal()
				if err != nil {
					t.Fatal(err)
				}
				if journal.HistoryPublish == nil || !journal.HistoryPublish.At.Equal(at) {
					t.Fatalf("idle publication heartbeat = %+v; want %v", journal.HistoryPublish, at)
				}
				projected.Pass = journal.History
				if projected.Pass == nil || !projected.Pass.FinishedAt.Equal(at) {
					t.Fatalf("idle publication projected pass = %+v; want finished_at=%v", projected.Pass, at)
				}
				if streamStore.viewLoads != 0 {
					t.Fatalf("idle publication decoded the full view %d times", streamStore.viewLoads)
				}
			}
			if tc.changed {
				rec := tc.records[0]
				rec.Rows = append(rec.Rows, usagecache.HistoryRow{Hash: 900, At: at.UnixNano() + 900, Line: 900,
					Refs: [3]uint32{0, 1, 2}, Prompt: 10, Counts: [5]int64{10, 1, 0, 0, 0}})
				if err := publishStore.SaveRecord(rec); err != nil {
					t.Fatal(err)
				}
				index, err := publishStore.LoadIndex()
				if err != nil {
					t.Fatal(err)
				}
				index.Files[rec.Path] = rec.File
				index.Revision++
				if err := publishStore.SaveIndex(index); err != nil {
					t.Fatal(err)
				}
				if tc.staleDigest {
					otherRoot, err := usagecache.New(filepath.Join(home, "other-usage"))
					if err != nil {
						t.Fatal(err)
					}
					otherHistory, err := otherRoot.History()
					if err != nil {
						t.Fatal(err)
					}
					other := otherHistory.(*usagecache.HistoryStore)
					raw, found, err := base.LoadHistoryView()
					if err != nil || !found {
						t.Fatalf("previous view for digest mismatch: found=%v %v", found, err)
					}
					previous, err := boardusage.DecodeHistoryView(raw)
					if err != nil {
						t.Fatal(err)
					}
					previous.SourceTime = previous.SourceTime.Add(time.Second)
					alternate, err := boardusage.EncodeHistoryView(previous)
					if err != nil {
						t.Fatal(err)
					}
					if err := other.SaveHistoryView(alternate); err != nil {
						t.Fatal(err)
					}
					streamStore.SetAlternateSource(other)
				}
				at = at.Add(time.Hour)
				if streamStore != nil {
					streamStore.viewLoads = 0
				}
				if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, publishStore); err != nil {
					t.Fatal(err)
				}
				view, err := loadHistoryView(publishStore)
				if err != nil {
					t.Fatal(err)
				}
				if !tc.staleDigest && len(view.ErrorCodes) != 0 {
					t.Fatalf("changed publish after idle returned recovery codes %v", view.ErrorCodes)
				}
				// A splice-capable changed pass must reuse the verified previous view
				// rather than decoding it or falling back to a full write.
				if tc.idle && streamStore.spliceWrites != 1 && !tc.staleDigest {
					t.Fatalf("changed publish after idle: splice writes=%d; want 1", streamStore.spliceWrites)
				}
				if byteStore != nil && byteStore.viewSaves != 2 {
					t.Fatalf("byte-only store writes=%d; want full initial and changed writes", byteStore.viewSaves)
				}
				if tc.staleDigest {
					if streamStore.spliceWrites != 0 {
						t.Fatalf("digest-mismatched splice committed %d writes", streamStore.spliceWrites)
					}
					if !slices.Contains(view.ErrorCodes, "history_recovered") {
						t.Fatalf("full fallback recovery codes = %v", view.ErrorCodes)
					}
					full, err := boardusage.NewHistoryMerger(base).MergeListPrices(cfg.Prices)
					if err != nil {
						t.Fatal(err)
					}
					view.Merge.Stats.Elapsed, full.Stats.Elapsed = 0, 0
					diskView := *view
					diskView.Pass = nil
					gotJSON, err := boardusage.EncodeHistoryView(diskView)
					if err != nil {
						t.Fatal(err)
					}
					fullJSON, err := boardusage.EncodeHistoryView(boardusage.HistoryViewSnapshot{Schema: boardusage.HistoryViewSchema, SourceTime: view.SourceTime, Merge: full, ErrorCodes: view.ErrorCodes})
					if err != nil {
						t.Fatal(err)
					}
					if string(gotJSON) != string(fullJSON) {
						t.Fatalf("fallback is not a full encode\n got=%.400s\nfull=%.400s", gotJSON, fullJSON)
					}
				}
			}
			if tc.restart {
				if store.viewSaves != 0 {
					t.Fatalf("restart rewrote an up-to-date view %d times", store.viewSaves)
				}
				store.recordLoads = 0
				at = at.Add(time.Hour)
				if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
					t.Fatal(err)
				}
				if store.recordLoads != 0 {
					t.Fatalf("pass after restart read %d history records; want 0", store.recordLoads)
				}
			}
		})
	}
}

// Regression for PR #2318 review finding 1: when another collector/publisher
// holds the history lock, publishHistoryView (both cold and warm fast-path)
// must fail closed with ErrHistoryBusy when its time ends, name the holder, and
// leave view.json and journal untouched.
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
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		pubErr := tc.pub.publishHistoryView(ctx, cfg, fx, &heldHistoryStore{countingHistoryStore: store})
		cancel()
		if !errors.Is(pubErr, boardusage.ErrHistoryBusy) || !strings.Contains(pubErr.Error(), "process 42 in /work/other held it until the time of this pass ended") {
			t.Fatalf("%s busy publish err = %v, want ErrHistoryBusy with its holder", tc.name, pubErr)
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

// heldHistoryStore refuses the lock a number of times, or always at zero.
type heldHistoryStore struct {
	*countingHistoryStore
	refusals int
	tries    int
}

func (s *heldHistoryStore) TryLock() (func(), bool, error) {
	if s.tries++; s.refusals == 0 || s.tries <= s.refusals {
		return nil, false, nil
	}
	return s.countingHistoryStore.TryLock()
}

func (s *heldHistoryStore) LockHolder() string { return "process 42 in /work/other" }

func (s *heldHistoryStore) LoadModelCostHistory(project string) ([]byte, bool) {
	return s.HistoryViewPersistence.(modelCostHistoryPersistence).LoadModelCostHistory(project)
}

func (s *heldHistoryStore) SaveModelCostHistory(project string, data []byte) error {
	return s.HistoryViewPersistence.(modelCostHistoryPersistence).SaveModelCostHistory(project, data)
}

// Field defect: a pass that met the lock of another project's pass gave its
// whole collection up with "history store is busy". A collection that used all
// its time gave up too, and the next pass started from the same place.
func TestHistoryPublicationWaitsForTheLockAndPublishesAPartialCollection(t *testing.T) {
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
	source := filepath.Join(home, "transcripts")
	path := filepath.Join(source, "projects", "demo", "one.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	row := `{"sessionId":"session","requestId":"request","timestamp":"2026-12-08T10:00:00Z","version":"2.1.267","cwd":"/work/demo","type":"assistant","message":{"id":"one","model":"claude-sonnet-4-6","usage":{"input_tokens":1,"output_tokens":2}}}` + "\n"
	if err := os.WriteFile(path, []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	fx := edge.Effects{Clock: func() time.Time { return at }, Store: root, History: boardusage.NewHistoryDecoder(),
		Command: func(context.Context, edge.Command) edge.CommandReply { return edge.CommandReply{} }}
	cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {source}}}
	ref := boardusage.SessionRef{Harness: boardusage.Claude, ID: "session"}
	request := &modelCostRequest{project: "project", filter: boardusage.HistoryResponseFilter{Windows: map[boardusage.SessionRef][]boardusage.HistoryWindow{ref: {{}}}}}
	pass := func(collectBy time.Time) modelCostHistoryDocument {
		t.Helper()
		store := &heldHistoryStore{countingHistoryStore: &countingHistoryStore{HistoryViewPersistence: history.(edge.HistoryViewPersistence)}, refusals: 2}
		if err := (&historyPublisher{collectBy: collectBy, modelCost: request}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
			t.Fatal(err)
		}
		document, found := loadModelCostHistoryDocument(history, "project")
		if !found || !document.ReadAt.Equal(at) {
			t.Fatalf("answer found %t, read at %s, want %s", found, document.ReadAt, at)
		}
		return document
	}
	if first := pass(time.Time{}); first.Incomplete || len(first.Conversations) != 1 || len(first.Conversations[0].Lines) != 1 {
		t.Fatalf("answer after a wait = %+v", first)
	}
	at = at.Add(transcriptInterval)
	if err := os.WriteFile(path, []byte(row+strings.ReplaceAll(strings.ReplaceAll(row, "request\"", "second\""), `"one"`, `"two"`)), 0o600); err != nil {
		t.Fatal(err)
	}
	if partial := pass(time.Now()); !partial.Incomplete {
		t.Fatalf("answer after a collection without time = %+v, want it marked incomplete", partial)
	}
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

	// 1. Cold publish writes view.json via SaveHistoryViewStream.
	if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	firstView, err := loadHistoryView(base)
	if err != nil || firstView == nil || len(firstView.Merge.Buckets) != 1 || firstView.Merge.Buckets[0].Counts.In != 1000 {
		t.Fatalf("first streamed view = %+v, %v", firstView, err)
	}
	if firstView.Pass != nil {
		t.Fatalf("first streamed view persisted Pass: %+v", firstView.Pass)
	}
	if j, err := base.LoadJournal(); err != nil || j.History == nil {
		t.Fatalf("first streamed journal missing Pass: %+v, %v", j.History, err)
	}

	// 2. Append a second turn (revision advances with verified on-disk view).
	line2 := `{"type":"assistant","timestamp":"2026-12-12T10:05:00Z","sessionId":"s1","cwd":"/work/repo","requestId":"req-2","message":{"id":"msg-2","model":"claude-opus-4-6","usage":{"input_tokens":500,"output_tokens":100}}}` + "\n"
	if err := os.WriteFile(sessionPath, []byte(line1+line2), 0o600); err != nil {
		t.Fatal(err)
	}
	at = at.Add(15 * time.Minute)
	if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
		t.Fatal(err)
	}
	secondView, err := loadHistoryView(base)
	if err != nil || secondView == nil || len(secondView.Merge.Buckets) != 1 || secondView.Merge.Buckets[0].Counts.In != 1500 {
		t.Fatalf("updated streamed view = %+v, %v", secondView, err)
	}
	if secondView.Pass != nil {
		t.Fatalf("second streamed view persisted Pass: %+v", secondView.Pass)
	}
	if j, err := base.LoadJournal(); err != nil || j.History == nil {
		t.Fatalf("second streamed journal missing Pass: %+v, %v", j.History, err)
	}

	// 3. Revision advance with hash-verified on-disk view and LoadJournal failure
	// skips decoding the previous view yet must still publish the new buckets
	// and record collection_error while keeping the journal pass updated.
	line3 := `{"type":"assistant","timestamp":"2026-12-12T10:10:00Z","sessionId":"s1","cwd":"/work/repo","requestId":"req-3","message":{"id":"msg-3","model":"claude-opus-4-6","usage":{"input_tokens":250,"output_tokens":50}}}` + "\n"
	if err := os.WriteFile(sessionPath, []byte(line1+line2+line3), 0o600); err != nil {
		t.Fatal(err)
	}
	journalBeforeFailure, err := base.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	store.failJournalLoad = true
	at = at.Add(15 * time.Minute)
	if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err == nil || !strings.Contains(err.Error(), "forced journal read failure") {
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
	journalAfterFailure, err := base.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	if afterJournalFail.Pass != nil || journalAfterFailure.History == nil || reflect.DeepEqual(journalAfterFailure.History, journalBeforeFailure.History) {
		t.Fatalf("journal after failure did not record the new pass: view.Pass=%+v journal=%+v previous=%+v", afterJournalFail.Pass, journalAfterFailure.History, journalBeforeFailure.History)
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
	if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); !errors.Is(err, edge.ErrCorrupt) {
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

func TestHistoryPublicationUpgradesLegacyViewOnce(t *testing.T) {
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
	store := history.(edge.HistoryViewPersistence)
	legacy := []byte(`{"schema":1,"merge":{"Buckets":[],"Stats":{"Rows":0}},"pass":{"state":"complete","started_at":"2026-12-09T11:00:00Z","finished_at":"2026-12-09T11:00:01Z"},"source_time":"2026-12-09T12:00:00Z","error_codes":[]}`)
	if err := store.SaveHistoryView(legacy); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	fx := edge.Effects{Clock: func() time.Time { return at }, Store: root, History: boardusage.NewHistoryDecoder()}
	cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {filepath.Join(home, "empty")}}}
	for pass := 0; pass < 2; pass++ {
		at = at.Add(time.Hour)
		if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
			t.Fatal(err)
		}
		raw, found, err := store.LoadHistoryView()
		if err != nil || !found {
			t.Fatalf("view read: found=%t %v", found, err)
		}
		var head struct {
			Schema int             `json:"schema"`
			Pass   json.RawMessage `json:"pass"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			t.Fatal(err)
		}
		if head.Schema != boardusage.HistoryViewSchema || len(head.Pass) != 0 {
			t.Fatalf("pass %d left schema %d pass=%s on disk", pass, head.Schema, string(head.Pass))
		}
		if pass == 0 {
			continue
		}
		before := append([]byte(nil), raw...)
		at = at.Add(time.Hour)
		if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, store); err != nil {
			t.Fatal(err)
		}
		after, found, err := store.LoadHistoryView()
		if err != nil || !found || !slices.Equal(before, after) {
			t.Fatalf("second idle pass rewrote pass-free schema-1 view: found=%t equal=%t %v", found, slices.Equal(before, after), err)
		}
	}
}

// Seen in review: a transcript child that was killed while it wrote left its
// temporary file in the history folder for ever.
func TestHistoryPublicationRemovesFilesOfKilledWriters(t *testing.T) {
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
	dir := filepath.Join(home, "usage", "history-v1")
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	old, young := at.Add(-2*time.Hour), at.Add(-time.Minute)
	const temp = ".journal.json.tmp-1798331275022819000-92708-2536b274ba94"
	for name, c := range map[string]struct {
		mtime  time.Time
		folder bool
	}{
		temp: {mtime: old},
		".merge.state.tmp-1798331275022819000-92708-2536b274ba94": {mtime: young},
		".view.json.tmp-1798331275022819000-92708-2536b274ba94":   {mtime: old, folder: true},
		".journal.json.tmp-mine":                                  {mtime: old},
	} {
		path := filepath.Join(dir, name)
		if c.folder {
			err = os.MkdirAll(path, 0o700)
		} else if err = os.MkdirAll(dir, 0o700); err == nil {
			err = os.WriteFile(path, []byte("x"), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, c.mtime, c.mtime); err != nil {
			t.Fatal(err)
		}
	}
	fx := edge.Effects{Clock: func() time.Time { return at }, Store: root, History: boardusage.NewHistoryDecoder()}
	cfg := boardusage.Config{Homes: map[string][]string{boardusage.Claude: {filepath.Join(home, "none")}}}
	if err := (&historyPublisher{}).publishHistoryView(context.Background(), cfg, fx, history.(edge.HistoryViewPersistence)); err != nil {
		t.Fatal(err)
	}
	left, err := filepath.Glob(filepath.Join(dir, ".*.tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 3 || slices.Contains(left, filepath.Join(dir, temp)) {
		t.Fatalf("temporary names left = %q, want all but %s", left, temp)
	}
}
