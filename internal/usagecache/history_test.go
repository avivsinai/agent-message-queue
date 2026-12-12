package usagecache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func historyFixtureRecord(path string) HistoryRecord {
	cost := 1.25
	file := HistoryFile{Harness: "pi", Session: "session", Parent: "parent-file", Fingerprint: "rows-v1",
		Cursor: HistoryCursor{Size: 100, MtimeNS: 20, Offset: 100, LastLine: 40, Boundary: "boundary", HeaderHash: "header"}}
	return HistoryRecord{Path: path, Fingerprint: file.Fingerprint, File: file,
		Strings: []string{"session", "/work/demo", "model"},
		Rows: []HistoryRow{{Hash: 99, At: 123, Line: 60, Refs: [3]uint32{0, 1, 2}, Subagent: true,
			Prompt: 80, Counts: [5]int64{10, 20, 30, 25, 5}, Cost: &cost, CostKind: 2}}}
}

func TestHistoryStoreRoundTripAndIndependentWrites(t *testing.T) {
	store, err := newHistoryStore(filepath.Join(t.TempDir(), "history"))
	if err != nil {
		t.Fatal(err)
	}
	a, b := "/work/a.jsonl", "/work/b.jsonl"
	recordA := historyFixtureRecord(a)
	if err := store.SaveRecord(recordA); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRecord(historyFixtureRecord(b)); err != nil {
		t.Fatal(err)
	}
	beforeB, err := os.ReadFile(filepath.Join(store.dir, historyRecordName(b)))
	if err != nil {
		t.Fatal(err)
	}
	recordA.Rows[0].Counts[0]++
	if err := store.SaveRecord(recordA); err != nil {
		t.Fatal(err)
	}
	afterB, err := os.ReadFile(filepath.Join(store.dir, historyRecordName(b)))
	if err != nil {
		t.Fatal(err)
	}
	if string(beforeB) != string(afterB) {
		t.Fatal("one transcript write changed another transcript's record")
	}
	recordA.Schema = historySchema
	got, found, err := store.LoadRecord(a)
	if err != nil || !found || !reflect.DeepEqual(got, recordA) {
		t.Fatalf("round trip = %+v, %v, %v; want %+v", got, found, err, recordA)
	}
	file := recordA.File
	if err := store.SaveIndex(HistoryIndex{Revision: 7, Files: map[string]HistoryFile{a: file}}); err != nil {
		t.Fatal(err)
	}
	index, err := store.LoadIndex()
	if err != nil || index.Revision != 7 || !reflect.DeepEqual(index.Files[a], file) {
		t.Fatalf("index = %+v, %v", index, err)
	}
	recordA.Rows[0].Refs[0] = 99
	if err := store.SaveRecord(recordA); err == nil {
		t.Fatal("dangling string reference was accepted")
	}
}

func TestHistoryLockIsIndependentFromFacts(t *testing.T) {
	root, err := New(filepath.Join(t.TempDir(), "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	releaseFacts, ok, err := root.TryLock()
	if err != nil || !ok {
		t.Fatalf("facts lock: %t, %v", ok, err)
	}
	defer releaseFacts()
	releaseHistory, ok, err := history.TryLock()
	if err != nil || !ok {
		t.Fatalf("history lock while facts held: %t, %v", ok, err)
	}
	releaseHistory()
}

func TestHistoryJournalCorruptionIsTyped(t *testing.T) {
	store, err := newHistoryStore(filepath.Join(t.TempDir(), "history"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJournal(edge.Journal{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.dir, historyJournal), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadJournal(); !errors.Is(err, edge.ErrCorrupt) {
		t.Fatalf("corrupt journal error is not recoverable: %v", err)
	}
	if err := store.SetAsideJournal(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadJournal(); err != nil {
		t.Fatalf("journal did not recover: %v", err)
	}
}

func TestHistoryRecoveryRetainsValidRecords(t *testing.T) {
	for _, withLinkFailure := range []bool{false, true} {
		t.Run(map[bool]string{false: "hard link", true: "stream copy"}[withLinkFailure], func(t *testing.T) {
			store, err := newHistoryStore(filepath.Join(t.TempDir(), "history"))
			if err != nil {
				t.Fatal(err)
			}
			record := historyFixtureRecord("/work/pruned.jsonl")
			record.File.Missing = true
			if err := store.SaveRecord(record); err != nil {
				t.Fatal(err)
			}
			corrupt := []byte("corrupt")
			if err := os.WriteFile(filepath.Join(store.dir, historyIndexFile), corrupt, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.LoadIndex(); err == nil {
				t.Fatal("corrupt index was accepted")
			}
			linkCalls := 0
			if withLinkFailure {
				original := historyIndexLink
				historyIndexLink = func(_, _ string) error {
					linkCalls++
					return errors.New("links are unavailable")
				}
				defer func() { historyIndexLink = original }()
			}
			if err := store.SetAsideIndex(); err != nil {
				t.Fatal(err)
			}
			if withLinkFailure && linkCalls != 1 {
				t.Fatalf("filesystem link attempts = %d, want one", linkCalls)
			}
			backup, err := os.ReadFile(filepath.Join(store.dir, historyIndexFile+".unreadable"))
			if err != nil || !reflect.DeepEqual(backup, corrupt) {
				t.Fatalf("recovery backup = %q, %v; want %q", backup, err, corrupt)
			}
			budget := int64(maxHistoryIndex)
			records, after, _, _, _, err := store.RecoverRecords(context.Background(), "", &budget, nil)
			file, kept := records[record.Path]
			if err != nil || len(records) != 1 || !kept || !file.Missing || file.RecordSize == 0 || after != "" {
				t.Fatalf("recovered records = %+v, %v", records, err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			records, after, _, _, _, err = store.RecoverRecords(ctx, "", &budget, nil)
			if !errors.Is(err, context.Canceled) || len(records) != 0 || after != "" {
				t.Fatalf("canceled recovery decoded records: records=%d after=%q err=%v", len(records), after, err)
			}
		})
	}
}
