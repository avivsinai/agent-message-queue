package usage

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func historyTestStore(t *testing.T) edge.HistoryPersistence {
	t.Helper()
	root, err := usagecache.New(filepath.Join(t.TempDir(), "usage"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := root.History()
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func mergeRecord(path, harness, session, model string, hash uint64, at int64, input int64) usagecache.HistoryRecord {
	file := usagecache.HistoryFile{Harness: harness, Session: session, Cwd: "/work/demo", Fingerprint: "merge-test",
		Cursor: usagecache.HistoryCursor{Size: 1, Offset: 1}}
	return usagecache.HistoryRecord{Path: path, Fingerprint: file.Fingerprint, File: file,
		Strings: []string{session, "/work/demo", model},
		Rows: []usagecache.HistoryRow{{Hash: hash, At: at, Refs: [3]uint32{0, 1, 2}, Prompt: input,
			Counts: [5]int64{input, 2, 0, 0, 0}}}}
}

func TestHistoryMergeSelectsBeforeBucketing(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		store := historyTestStore(t)
		at := time.Date(2026, 12, 8, 10, 20, 0, 0, time.UTC).UnixNano()
		records := []usagecache.HistoryRecord{
			mergeRecord("/work/a.jsonl", "claude", "session", "claude-sonnet-4-6", 42, at, 20),
			mergeRecord("/work/b.jsonl", "claude", "session", "claude-opus-4-6", 42, at, 30),
			mergeRecord("/work/c.jsonl", "claude", "session", "claude-sonnet-4-6", 42, at-1, 10),
			mergeRecord("/work/d.jsonl", "pi", "other", "unknown-model", 43, at, 7),
		}
		records[3].Rows = append(records[3].Rows, usagecache.HistoryRow{Hash: 44, At: at, Refs: [3]uint32{0, 1, 2}, Prompt: 8, Counts: [5]int64{8, 2, 0, 0, 0}})
		if reverse {
			records[0], records[1] = records[1], records[0]
		}
		files := map[string]usagecache.HistoryFile{}
		for _, record := range records {
			if err := store.SaveRecord(record); err != nil {
				t.Fatal(err)
			}
			files[record.Path] = record.File
		}
		if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
			t.Fatal(err)
		}
		merger := NewHistoryMerger(store)
		merged, err := merger.Merge(shipped)
		if err != nil {
			t.Fatal(err)
		}
		var total int64
		for _, bucket := range merged.Buckets {
			total += bucket.Counts.In
			if bucket.Subagent {
				t.Fatal("test bucket combined different response rows")
			}
		}
		if total != 45 { // newest equal-time path b=30; idless-style d rows 7+8.
			t.Fatalf("reverse=%t: merged input=%d, buckets=%+v", reverse, total, merged.Buckets)
		}
		winner := merged.Buckets[0]
		if winner.Model != "claude-opus-4-6" || winner.Session != "session" || winner.Counts.In != 30 {
			t.Fatalf("latest metadata did not follow the selected row: %+v", winner)
		}
		cached, err := merger.Merge(shipped)
		if err != nil || !cached.Stats.CacheHit {
			t.Fatalf("cache = %+v, %v", cached.Stats, err)
		}
	}
}

func TestHistoryMergePricesEachResponse(t *testing.T) {
	store := historyTestStore(t)
	at := time.Date(2026, 12, 8, 10, 20, 0, 0, time.UTC).UnixNano()
	files := map[string]usagecache.HistoryFile{}
	for i := 1; i <= 2; i++ {
		record := mergeRecord("/work/response-"+string(rune('a'+i))+".jsonl", "pi", "session", "gpt-5.5", uint64(i), at, 300_000)
		record.Rows[0].Counts[1] = 0
		if err := store.SaveRecord(record); err != nil {
			t.Fatal(err)
		}
		files[record.Path] = record.File
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
		t.Fatal(err)
	}
	merged, err := NewHistoryMerger(store).Merge(shipped)
	if err != nil {
		t.Fatal(err)
	}
	if len(merged.Buckets) != 1 || merged.Buckets[0].Counts.Cost == nil || *merged.Buckets[0].Counts.Cost != 6 {
		t.Fatalf("hour bucket priced after aggregation or used recorded cost: %+v", merged.Buckets)
	}
}

func TestHistoryMergePendingKeepsLastGoodResult(t *testing.T) {
	store := historyTestStore(t)
	record := mergeRecord("/work/a.jsonl", "claude", "session", "claude-sonnet-4-6", 42, time.Now().UnixNano(), 20)
	if err := store.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	index := usagecache.HistoryIndex{Revision: 1, Files: map[string]usagecache.HistoryFile{record.Path: record.File}}
	if err := store.SaveIndex(index); err != nil {
		t.Fatal(err)
	}
	merger := NewHistoryMerger(store)
	before, err := merger.Merge(shipped)
	if err != nil || len(before.Buckets) != 1 {
		t.Fatalf("initial merge = %#v, err=%v", before, err)
	}
	index.Pending = true
	if err := store.SaveIndex(index); err != nil {
		t.Fatal(err)
	}
	got, err := merger.Merge(shipped)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Stats.Pending || !got.Stats.CacheHit || !reflect.DeepEqual(got.Buckets, before.Buckets) || got.Stats.Rows != before.Stats.Rows {
		t.Fatalf("pending merge = %#v, before = %#v", got, before)
	}
}

func TestHistoryMergePendingWithoutCacheReportsCollecting(t *testing.T) {
	store := historyTestStore(t)
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Pending: true}); err != nil {
		t.Fatal(err)
	}
	got, err := NewHistoryMerger(store).Merge(shipped)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Stats.Pending || got.Stats.CacheHit || len(got.Buckets) != 0 {
		t.Fatalf("pending merge without cache = %#v; must report collecting", got)
	}
}

func TestHistoryMergeTablePriceOverridesRecordedAndPriceEditsInvalidate(t *testing.T) {
	store := historyTestStore(t)
	record := mergeRecord("/work/recorded.jsonl", "pi", "session", "claude-sonnet-5-5", 1, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano(), 1_000_000)
	recorded := 0.01
	record.Rows[0].Counts[1] = 0
	record.Rows[0].Cost, record.Rows[0].CostKind = &recorded, 2
	if err := store.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: map[string]usagecache.HistoryFile{record.Path: record.File}}); err != nil {
		t.Fatal(err)
	}
	merger := NewHistoryMerger(store)
	merged, err := merger.Merge(shipped)
	if err != nil || len(merged.Buckets) != 1 || merged.Buckets[0].Counts.Cost == nil || *merged.Buckets[0].Counts.Cost != 2 {
		t.Fatalf("history table price = %+v, %v", merged.Buckets, err)
	}
	record.Rows[0].Cost, record.Rows[0].CostKind = nil, 0
	if err := store.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 2, Files: map[string]usagecache.HistoryFile{record.Path: record.File}}); err != nil {
		t.Fatal(err)
	}
	first, err := merger.Merge(shipped)
	if err != nil || len(first.Buckets) != 1 {
		t.Fatal(err)
	}
	edited := shipped
	edited.Models = append([]Price(nil), shipped.Models...)
	for i := range edited.Models {
		if edited.Models[i].Match == record.Strings[2] {
			edited.Models[i].Input *= 2
		}
	}
	second, err := merger.Merge(edited)
	if err != nil || second.Stats.CacheHit {
		t.Fatalf("price edit kept cached results: %+v, %v", second.Stats, err)
	}
	if second.Buckets[0].Counts.Cost == nil || *second.Buckets[0].Counts.Cost != 4 || second.Buckets[0].Counts.Out != 0 {
		t.Fatalf("effective price edit did not change the next merge: %+v", second.Buckets)
	}
}

func TestHistoryMergeNeverPricesUnknownVersionRows(t *testing.T) {
	store := historyTestStore(t)
	record := mergeRecord("/work/unverified.jsonl", "claude", "session", "claude-sonnet-5-5", 1, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano(), 1_000_000)
	recorded := 99.0
	record.Rows[0].Cost = &recorded
	record.Rows[0].CostKind = 2
	record.Rows[0].UnknownVersion = true
	if err := store.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: map[string]usagecache.HistoryFile{record.Path: record.File}}); err != nil {
		t.Fatal(err)
	}
	merged, err := NewHistoryMerger(store).Merge(shipped)
	if err != nil || len(merged.Buckets) != 1 {
		t.Fatalf("unknown-version merge = %+v, %v", merged.Buckets, err)
	}
	bucket := merged.Buckets[0]
	if bucket.Counts.In != 1_000_000 || bucket.Counts.Unpriced != 1_000_002 || bucket.Counts.Cost != nil || bucket.CostKind != "" {
		t.Fatalf("unknown-version row was priced: %+v", bucket)
	}
}

func TestHistoryFamilyNameUsesLongestOverlap(t *testing.T) {
	prices := Prices{Families: map[string]string{"k2": "k2-full", "kimi-k2": "kimi-k2-full", "a": "a-full", "b": "b-full"}}
	for _, tc := range []struct{ model, want string }{{"kimi-k2-pro", "kimi-k2"}, {"demo-b-a", "a"}} {
		for i := 0; i < 100; i++ {
			if family := historyFamilyName(tc.model, prices); family != tc.want {
				t.Fatalf("family of %q = %q, want %q", tc.model, family, tc.want)
			}
		}
	}
}

func TestHistoryMergeResolvesOnlySessionFamilies(t *testing.T) {
	store := historyTestStore(t)
	start := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano()
	records := []usagecache.HistoryRecord{
		mergeRecord("/work/bare.jsonl", "claude", "split", "claude-sonnet", 1, start, 5),
		mergeRecord("/work/variant.jsonl", "claude", "split", "claude-sonnet-5-5", 2, start+1, 7),
		mergeRecord("/work/nick.jsonl", "claude", "split", "gpt-default", 3, start+2, 11),
		mergeRecord("/work/pi-bare.jsonl", "pi", "pi-split", "claude-sonnet", 4, start, 13),
		mergeRecord("/work/pi-variant.jsonl", "pi", "pi-split", "claude-sonnet-5-5[1m]", 5, start+1, 17),
		mergeRecord("/work/observed-opus.jsonl", "claude", "split", "claude-opus-4-5", 6, start+4, 19),
		mergeRecord("/work/bare-opus.jsonl", "claude", "split", "opus", 7, start+5, 23),
	}
	files := map[string]usagecache.HistoryFile{}
	for _, record := range records {
		if err := store.SaveRecord(record); err != nil {
			t.Fatal(err)
		}
		files[record.Path] = record.File
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
		t.Fatal(err)
	}
	merged, err := NewHistoryMerger(store).Merge(shipped)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int64{}
	for _, bucket := range merged.Buckets {
		seen[bucket.Session+"/"+bucket.Harness+"/"+bucket.Model] += bucket.Counts.In
	}
	for _, tc := range []struct {
		key   string
		total int64
	}{
		{"split/claude/claude-sonnet-5-5", 12},
		{"pi-split/pi/claude-sonnet-5-5", 30},
		{"split/claude/claude-opus-4-5", 42},
		{"split/claude/gpt-default", 11},
	} {
		if seen[tc.key] != tc.total {
			t.Errorf("%s = %d, want %d; all=%v", tc.key, seen[tc.key], tc.total, seen)
		}
	}
}
