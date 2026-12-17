package usage

import (
	"testing"
	"time"

	edge "github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestHistoryIncrementalMatchesFullView(t *testing.T) {
	store := historyTestStore(t)
	at := time.Date(2026, 12, 16, 10, 20, 0, 0, time.UTC).UnixNano()
	a := mergeRecord("/work/a.jsonl", "claude", "session-a", "claude-sonnet-4-6", 1, at, 20)
	b := mergeRecord("/work/b.jsonl", "pi", "session-b", "gpt-5.5", 2, at+1, 30)
	// A second record in the same session and a bare alias must be recomputed
	// together with the changed record, not retained as an independent winner.
	c := mergeRecord("/work/c.jsonl", "claude", "session-a", "claude-sonnet-4-5", 3, at+2, 40)
	c.Strings[2] = "sonnet"
	files := map[string]edge.HistoryFile{}
	revision := uint64(1)
	save := func(records ...edge.HistoryRecord) {
		t.Helper()
		for _, record := range records {
			if err := store.SaveRecord(record); err != nil {
				t.Fatal(err)
			}
			size, mtime, err := store.StatRecord(record.Path)
			if err != nil {
				t.Fatal(err)
			}
			file := record.File
			file.RecordSize, file.RecordMtimeNS = size, mtime
			files[record.Path] = file
		}
		if err := store.SaveIndex(edge.HistoryIndex{Revision: revision, Files: files}); err != nil {
			t.Fatal(err)
		}
	}
	save(a, b, c)
	merger := NewHistoryMerger(store)
	initial, err := merger.MergeListPrices(shipped)
	if err != nil {
		t.Fatal(err)
	}
	if !merger.Commit() {
		t.Fatal("initial merge did not commit")
	}
	previous := initial
	var last HistoryMerge
	step := func(name string, selected int) {
		t.Helper()
		_, ok, err := merger.PrepareIncrementalListPrices(shipped, previous)
		if err != nil {
			t.Fatalf("%s preparation: %v", name, err)
		}
		if ok != (selected > 0) {
			t.Fatalf("%s incremental preparation = %v", name, ok)
		}
		got, err := merger.MergeListPrices(shipped)
		if err != nil {
			t.Fatalf("%s merge: %v", name, err)
		}
		if got.Stats.SelectedRecords != selected {
			t.Fatalf("%s selected %d records, want %d", name, got.Stats.SelectedRecords, selected)
		}
		full, err := NewHistoryMerger(store).MergeListPrices(shipped)
		if err != nil {
			t.Fatal(err)
		}
		got.Stats.Elapsed, full.Stats.Elapsed = 0, 0
		gotJSON, err := EncodeHistoryView(HistoryViewSnapshot{Schema: HistoryViewSchema, Merge: got, SourceTime: time.Unix(1, 0)})
		if err != nil {
			t.Fatal(err)
		}
		fullJSON, err := EncodeHistoryView(HistoryViewSnapshot{Schema: HistoryViewSchema, Merge: full, SourceTime: time.Unix(1, 0)})
		if err != nil {
			t.Fatal(err)
		}
		if string(gotJSON) != string(fullJSON) {
			t.Fatalf("%s incremental view differs", name)
		}
		if !merger.Commit() {
			t.Fatalf("%s did not commit", name)
		}
		last = got
		previous = got
	}

	// Collector ordering saves the compact record before updating index metadata.
	// Its body omits RecordSize and RecordMtimeNS; retention must use the index.
	a.Schema = 1
	a.Rows[0].Counts[0] = 200
	revision++
	save(a)
	step("late count and shared session", 2)

	// An unchanged-index pass must not clear or degrade retained index metadata.
	revision++
	if err := store.SaveIndex(edge.HistoryIndex{Revision: revision, Files: files}); err != nil {
		t.Fatal(err)
	}
	step("unchanged index", 0)
	b.Schema = 1
	b.Rows[0].Counts[0] = 300
	revision++
	save(b)
	step("second consecutive incremental pass", 1)

	d := mergeRecord("/work/d.jsonl", "claude", "session-d", "claude-opus-4-6", 4, at+3, 50)
	revision++
	save(d)
	step("new record", 1)

	// A new cross-record duplicate must take the safe full path, not be resolved
	// using only the affected sessions' previous aggregates.
	d.Schema = 1
	d.Rows[0].Hash = a.Rows[0].Hash
	d.Rows[0].At = a.Rows[0].At + 1
	d.Rows[0].Line = 1
	revision++
	save(d)
	step("cross-record duplicate", 0)
	if last.Stats.Rows != 3 {
		t.Fatalf("duplicate fallback rows=%d, want 3", last.Stats.Rows)
	}

	// The next ordinary change must reuse the full fallback's exact duplicate
	// and row-count state, not rebuild every record or count raw rows twice.
	b.Schema = 1
	b.Rows[0].Counts[0] = 400
	revision++
	save(b)
	step("increment after duplicate fallback", 1)
	if last.Stats.Rows != 3 {
		t.Fatalf("incremental duplicate rows=%d, want 3", last.Stats.Rows)
	}

	// A fingerprint change likewise invalidates retained record identity.
	a.Schema = 1
	a.File.Fingerprint = "changed"
	a.Fingerprint = a.File.Fingerprint
	revision++
	save(a)
	step("fingerprint change", 0)
}
