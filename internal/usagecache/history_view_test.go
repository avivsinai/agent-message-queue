package usagecache

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
	viewCodes := []string{"cache_read"}
	journal := edge.Journal{HistoryPublish: &edge.HistoryPublishAttempt{
		At: at, ErrorCode: "history_write", SourceTime: &at,
		ViewErrorCodes: &viewCodes,
		ViewSHA256:     "0000000000000000000000000000000000000000000000000000000000000000",
	}}
	if err := store.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}
	got, err := store.LoadJournal()
	if err != nil || got.HistoryPublish == nil || !got.HistoryPublish.At.Equal(at) || got.HistoryPublish.ErrorCode != "history_write" {
		t.Fatalf("publication metadata = %+v, %v", got.HistoryPublish, err)
	}
	if got.HistoryPublish.SourceTime == nil || !got.HistoryPublish.SourceTime.Equal(at) || got.HistoryPublish.ViewErrorCodes == nil || !slices.Equal(*got.HistoryPublish.ViewErrorCodes, []string{"cache_read"}) {
		t.Fatalf("publication overlay metadata = %+v", got.HistoryPublish)
	}
	viewCodes = []string{}
	if err := store.SaveJournal(journal); err != nil {
		t.Fatal(err)
	}
	got, err = store.LoadJournal()
	if err != nil || got.HistoryPublish.ViewErrorCodes == nil || len(*got.HistoryPublish.ViewErrorCodes) != 0 {
		t.Fatalf("empty overlay was not preserved: %+v, %v", got.HistoryPublish, err)
	}
	for _, attempt := range []edge.HistoryPublishAttempt{{}, {At: time.Now(), ErrorCode: "raw filesystem error"}} {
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

	if err := store.SaveIndex(HistoryIndex{Revision: 8, Pending: true}); err != nil {
		t.Fatal(err)
	}
	pendingMeta, err := store.LoadIndexMeta()
	if !errors.Is(err, edge.ErrHistoryPending) || pendingMeta.Revision != 8 {
		t.Fatalf("pending LoadIndexMeta = %+v, %v", pendingMeta, err)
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
}
