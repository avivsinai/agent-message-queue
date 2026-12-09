package usagecache

import (
	"context"
	"reflect"
	"testing"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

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

var _ edge.HistoryViewPersistence = (*HistoryStore)(nil)
