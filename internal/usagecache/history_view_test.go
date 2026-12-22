package usagecache

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestHistoryStoreReadsDoNotCreateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history-v1")
	store, err := newHistoryStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadIndex(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadJournal(); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.LoadHistoryView(); err != nil || found {
		t.Fatalf("missing view = found %t, %v", found, err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("read created history directory: %v", err)
	}
	if err := store.SaveHistoryView([]byte(`{"schema":1}`)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		t.Fatalf("write did not create history directory: %v", err)
	}
}

func TestHistoryViewPersistsSeparatelyFromTranscriptRecords(t *testing.T) {
	store, err := newHistoryStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := historyFixtureRecord("/work/pruned.jsonl")
	record.File.Missing = true
	if err := store.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex(HistoryIndex{Revision: 1, Files: map[string]HistoryFile{record.Path: record.File}}); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"schema":1,"merge":{"buckets":[],"stats":{}},"source_time":"2026-12-09T12:00:00Z"}`)
	if err := store.SaveHistoryView(raw); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.LoadHistoryView()
	if err != nil || !found || !reflect.DeepEqual(got, raw) {
		t.Fatalf("persisted view = %s, found=%t, err=%v", got, found, err)
	}
	size, mtimeNS, err := store.StatHistoryView()
	// Persisted JSON state has one trailing newline.
	if err != nil || size != int64(len(raw))+1 || mtimeNS == 0 {
		t.Fatalf("view stamp = %d, %d, %v", size, mtimeNS, err)
	}
	index, err := store.LoadIndex()
	if err != nil || index.Revision != 1 {
		t.Fatalf("view changed the independent index: %+v, %v", index, err)
	}
	count, err := store.CountUnindexedRecords(context.Background(), map[string]edge.HistoryFile{record.Path: record.File})
	if err != nil || count != 0 {
		t.Fatalf("derived view counted as a transcript: count=%d, err=%v", count, err)
	}
	budget := int64(maxHistoryIndex)
	files, next, retry, _, _, err := store.RecoverRecords(context.Background(), "", &budget, nil)
	if err != nil || next != "" || retry || len(files) != 1 || !files[record.Path].Missing {
		t.Fatalf("records did not recover independently of the view: files=%+v next=%q retry=%t err=%v", files, next, retry, err)
	}
}

func TestHistoryPublishMetadataRoundTrip(t *testing.T) {
	store, err := newHistoryStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	verifiedAt := at.Add(-10 * time.Minute)
	journal := edge.Journal{HistoryPublish: &edge.HistoryPublishAttempt{At: at, VerifiedAt: &verifiedAt, ErrorCode: "history_write"}}
	if err := store.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}
	got, err := store.LoadJournal()
	if err != nil || got.HistoryPublish == nil || !got.HistoryPublish.At.Equal(at) || got.HistoryPublish.VerifiedAt == nil || !got.HistoryPublish.VerifiedAt.Equal(verifiedAt) || got.HistoryPublish.ErrorCode != "history_write" {
		t.Fatalf("publication metadata = %+v, %v", got.HistoryPublish, err)
	}
	// Clock correction may place verified_at after at; Validate must allow it.
	afterAt := at.Add(time.Hour)
	if err := store.SaveJournal(edge.Journal{HistoryPublish: &edge.HistoryPublishAttempt{At: at, VerifiedAt: &afterAt, ErrorCode: "history_write"}}); err != nil {
		t.Fatalf("verified_at after at was rejected: %v", err)
	}
	zero := time.Time{}
	for _, attempt := range []edge.HistoryPublishAttempt{
		{},
		{At: time.Now(), ErrorCode: "raw filesystem error"},
		{At: at, VerifiedAt: &zero, ErrorCode: "history_write"},
		{At: at, VerifiedAt: &verifiedAt},
	} {
		if err := store.SaveJournal(edge.Journal{HistoryPublish: &attempt}); err == nil {
			t.Fatalf("invalid publication metadata was accepted: %+v", attempt)
		}
	}
}

var _ edge.HistoryViewPersistence = (*HistoryStore)(nil)

// Regression test for agent-message-queue-2677: LoadIndexMeta, HashHistoryView,
// and SaveHistoryViewStream keep exact header/digest parity without decoding
// multi-MB maps or buffering full view payloads.
func TestHistoryIndexMetaAndStreamViewHashParity(t *testing.T) {
	store, err := newHistoryStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := historyFixtureRecord("/work/a.jsonl")
	if err := store.SaveIndex(HistoryIndex{
		Revision:       7,
		More:           true,
		Full:           true,
		UnindexedFiles: 4,
		Files:          map[string]HistoryFile{record.Path: record.File},
	}); err != nil {
		t.Fatal(err)
	}
	meta, err := store.LoadIndexMeta()
	if err != nil {
		t.Fatalf("LoadIndexMeta: %v", err)
	}
	if meta.Revision != 7 || !meta.More || !meta.Full || meta.UnindexedFiles != 4 || meta.Files != nil {
		t.Fatalf("LoadIndexMeta = %+v", meta)
	}

	// The recovery field is written after the file map, so the header alone
	// cannot report a pending index.
	if err := store.SaveIndex(HistoryIndex{
		Revision: 8,
		Files:    map[string]HistoryFile{record.Path: record.File},
		Recovery: &edge.HistoryRecovery{After: `/work/"a"\\.jsonl`},
	}); err != nil {
		t.Fatal(err)
	}
	pendingMeta, err := store.LoadIndexMeta()
	pendingIndex, indexErr := store.LoadIndex()
	pendingIndex.Files = nil
	if !errors.Is(err, edge.ErrHistoryPending) || !errors.Is(indexErr, edge.ErrHistoryPending) || !reflect.DeepEqual(pendingMeta, pendingIndex) {
		t.Fatalf("pending LoadIndexMeta = %+v, %v; LoadIndex = %+v, %v", pendingMeta, err, pendingIndex, indexErr)
	}

	raw := []byte(`{"schema":1,"merge":{"buckets":[],"stats":{"revision":7}},"source_time":"2026-12-12T12:00:00Z"}`)
	streamHash, err := store.SaveHistoryViewStream(func(w io.Writer) error {
		if _, err := w.Write(raw); err != nil {
			return err
		}
		_, err := w.Write([]byte{'\n'})
		return err
	})
	if err != nil {
		t.Fatalf("SaveHistoryViewStream: %v", err)
	}
	diskHash, found, err := store.HashHistoryView()
	if err != nil || !found {
		t.Fatalf("HashHistoryView: found=%t err=%v", found, err)
	}
	loaded, found, err := store.LoadHistoryView()
	if err != nil || !found {
		t.Fatalf("LoadHistoryView: found=%t err=%v", found, err)
	}
	wantHash := sha256.Sum256(loaded)
	if streamHash != wantHash || diskHash != wantHash || !reflect.DeepEqual(loaded, raw) {
		t.Fatalf("hash/content mismatch: stream=%x disk=%x want=%x loaded=%s", streamHash, diskHash, wantHash, loaded)
	}

	// PR #2750 review: moving the byte counter into TrimmedJSONHashWriter
	// let the last oversized chunk pass HashHistoryView without ErrCorrupt.
	oversize := filepath.Join(t.TempDir(), historyViewFile)
	f, err := os.OpenFile(oversize, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte{'{'}); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(edge.HistoryIndexLimit + 1); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	oversizeStore, err := newHistoryStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(oversize, filepath.Join(oversizeStore.dir, historyViewFile)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := oversizeStore.HashHistoryView(); !errors.Is(err, edge.ErrCorrupt) {
		t.Fatalf("oversized view hash = %v; want edge.ErrCorrupt", err)
	}

	// A #2739 review found that a read failure was mislabeled as corruption.
	// A directory opens successfully on Unix but cannot supply JSON bytes.
	if err := os.Remove(filepath.Join(store.dir, historyIndexFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(store.dir, historyIndexFile), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadIndexMeta(); err == nil || errors.Is(err, edge.ErrCorrupt) {
		t.Fatalf("LoadIndexMeta read failure = %v; want non-corruption error", err)
	}
}
