package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const modelCostNativeFixture = "native-private-exact-task-cost"

func modelCostHistoryFixture(t *testing.T) (edge.HistoryViewPersistence, string, time.Time) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "usage")
	root, err := usagecache.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	view, ok := store.(edge.HistoryViewPersistence)
	if !ok {
		t.Fatal("history store does not expose its view interface")
	}
	at := time.Date(2026, 12, 10, 8, 7, 6, 500, time.UTC)
	file := usagecache.HistoryFile{Harness: boardusage.Claude, Session: modelCostNativeFixture,
		Cwd: "/work/private", Fingerprint: "exact-task-cost", Cursor: usagecache.HistoryCursor{Size: 1, Offset: 1}}
	recorded := 1.25
	record := usagecache.HistoryRecord{Path: "/work/native-private.jsonl", Fingerprint: file.Fingerprint, File: file,
		Strings: []string{modelCostNativeFixture, "/work/private", "claude-sonnet-4-6"},
		Rows: []usagecache.HistoryRow{{Hash: 99, At: at.UnixNano(), Refs: [3]uint32{0, 1, 2},
			Counts: [5]int64{20, 2, 0, 0, 0}, Cost: &recorded, CostKind: 2}}}
	if err := store.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: map[string]usagecache.HistoryFile{record.Path: file}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJournal(edge.Journal{History: &edge.HistoryPass{State: "complete", StartedAt: at.Add(-time.Second), FinishedAt: at, ErrorCodes: []string{}}}); err != nil {
		t.Fatal(err)
	}
	return view, dir, at
}

func modelCostTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out[rel] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadModelCostHistoryUsesExactRowsWithoutWriting(t *testing.T) {
	store, dir, at := modelCostHistoryFixture(t)
	before := modelCostTree(t, dir)
	history, err := readModelCostHistory(store, boardusage.Prices{}, nil)
	if err != nil || history.partial || history.merger == nil {
		t.Fatalf("history = %#v, %v", history, err)
	}
	rows := history.rows[boardusage.SessionRef{Harness: boardusage.Claude, ID: modelCostNativeFixture}]
	if len(rows) != 1 || !rows[0].At.Equal(at) || rows[0].Counts.Cost == nil || *rows[0].Counts.Cost != 1.25 || rows[0].Counts.CostKind != "provider-billed" {
		t.Fatalf("exact rows = %+v", rows)
	}
	if _, err := readModelCostHistory(store, boardusage.Prices{}, history.merger); err != nil {
		t.Fatal(err)
	}
	if after := modelCostTree(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatal("read-only history adapter changed stored files")
	}
}

func TestReadModelCostHistoryMarksIncompleteEvidence(t *testing.T) {
	t.Run("pending index", func(t *testing.T) {
		store, _, _ := modelCostHistoryFixture(t)
		index, err := store.LoadIndex()
		if err != nil {
			t.Fatal(err)
		}
		index.Pending = true
		if err := store.SaveIndex(index); err != nil {
			t.Fatal(err)
		}
		history, err := readModelCostHistory(store, boardusage.Prices{}, nil)
		if err != nil || !history.partial || len(history.rows) != 0 {
			t.Fatalf("pending history = %#v, %v", history, err)
		}
	})
	t.Run("partial pass", func(t *testing.T) {
		store, _, at := modelCostHistoryFixture(t)
		if err := store.SaveJournal(edge.Journal{History: &edge.HistoryPass{State: "partial", StartedAt: at.Add(-time.Second), FinishedAt: at, ErrorCodes: []string{}}}); err != nil {
			t.Fatal(err)
		}
		history, err := readModelCostHistory(store, boardusage.Prices{}, nil)
		if err != nil || !history.partial || len(history.rows) != 1 {
			t.Fatalf("partial-pass history = %#v, %v", history, err)
		}
	})
	t.Run("capacity subset", func(t *testing.T) {
		store, _, _ := modelCostHistoryFixture(t)
		index, err := store.LoadIndex()
		if err != nil {
			t.Fatal(err)
		}
		index.Full = true
		if err := store.SaveIndex(index); err != nil {
			t.Fatal(err)
		}
		history, err := readModelCostHistory(store, boardusage.Prices{}, nil)
		if err != nil || !history.partial {
			t.Fatalf("capacity-limited history = %#v, %v", history, err)
		}
	})
	t.Run("missing store", func(t *testing.T) {
		history, err := readModelCostHistory(nil, boardusage.Prices{}, nil)
		if err == nil || !history.partial || history.rows != nil {
			t.Fatalf("missing history = %#v, %v", history, err)
		}
	})
}
