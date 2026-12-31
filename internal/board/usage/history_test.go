package usage

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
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
		recorded := 0.25
		records[1].Rows[0].Cost, records[1].Rows[0].CostKind = &recorded, 2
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
		if winner.Counts.Cost == nil || *winner.Counts.Cost != 0.25 || winner.CostKind != "provider-billed" {
			t.Fatalf("latest recorded cost did not follow the selected row: %+v", winner)
		}
		if merged.Responses != nil {
			t.Fatal("unfiltered bucket merge retained exact responses")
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

// Regression for the 0lzh review: response filtering must retain row-level
// Claude attribution and resolve duplicates before selecting a session.
func TestHistoryMergeResponsesPreservesGlobalAttribution(t *testing.T) {
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano()
	for _, test := range []struct {
		name    string
		records []edge.HistoryRecord
		ref     SessionRef
		want    int
	}{
		{name: "row session differs from file header", ref: SessionRef{Harness: "claude", ID: "file-id"}, want: 1, records: []edge.HistoryRecord{
			func() edge.HistoryRecord {
				record := mergeRecord("/work/file-id.jsonl", "claude", "from-header", "claude-sonnet-4-6", 41, at, 20)
				record.Strings[0] = "file-id"
				return record
			}(),
		}},
		{name: "newer duplicate outside selected session", ref: SessionRef{Harness: "claude", ID: "session-a"}, want: 0, records: []edge.HistoryRecord{
			mergeRecord("/work/a.jsonl", "claude", "session-a", "claude-sonnet-4-6", 42, at, 20),
			mergeRecord("/work/b.jsonl", "claude", "session-b", "claude-sonnet-4-6", 42, at+1, 30),
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := historyTestStore(t)
			files := map[string]usagecache.HistoryFile{}
			for _, record := range test.records {
				if err := store.SaveRecord(record); err != nil {
					t.Fatal(err)
				}
				files[record.Path] = record.File
			}
			if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
				t.Fatal(err)
			}
			merged, err := NewHistoryMerger(store).MergeResponsesReadOnly(shipped, HistoryResponseFilter{Windows: map[SessionRef][]HistoryWindow{test.ref: {{}}}})
			if err != nil {
				t.Fatal(err)
			}
			if got := len(merged.Responses[test.ref]); got != test.want {
				t.Fatalf("selected responses = %d, want %d: %#v", got, test.want, merged.Responses)
			}
		})
	}
}

// Regression for agent-message-queue-0lzh: compact global deduplication avoids
// second-pass loads, one merge shares one record root, and cache hits load none.
func TestHistoryMergeResponsesFiltersRowsAndCache(t *testing.T) {
	store := &historyCountingStore{HistoryPersistence: historyTestStore(t), stableVersion: true}
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano()
	a := mergeRecord("/work/a.jsonl", "claude", "session-a", "claude-sonnet-4-6", 42, at, 20)
	b := mergeRecord("/work/b.jsonl", "claude", "session-b", "claude-sonnet-4-6", 43, at, 20)
	for i, offset := range []int64{10, 20} {
		row := a.Rows[0]
		row.Hash, row.At = uint64(44+i), at+offset
		a.Rows = append(a.Rows, row)
	}
	duplicate := mergeRecord("/work/b-copy.jsonl", "claude", "session-copy", "claude-sonnet-4-6", 100, at+1, 30)
	records := []edge.HistoryRecord{a, b, duplicate}
	for i := 0; i < 20; i++ {
		suffix := string(rune('a' + i))
		records = append(records, mergeRecord("/work/extra-"+suffix+".jsonl", "claude", "session-extra-"+suffix, "claude-sonnet-4-6", uint64(100+i), at, 20))
	}
	files := map[string]usagecache.HistoryFile{}
	for _, record := range records {
		if err := store.SaveRecord(record); err != nil {
			t.Fatal(err)
		}
		files[record.Path] = record.File
	}
	// A stale missing marker must not hide a repaired record from either pass.
	repaired := files[a.Path]
	repaired.Missing = true
	files[a.Path] = repaired
	index := usagecache.HistoryIndex{Revision: 1, Files: files}
	if err := store.SaveIndex(index); err != nil {
		t.Fatal(err)
	}
	merger := NewHistoryMerger(store)
	refA := SessionRef{Harness: "claude", ID: "session-a"}
	refB := SessionRef{Harness: "claude", ID: "session-b"}
	window := []HistoryWindow{{Since: time.Unix(0, at), Until: time.Unix(0, at+1)}}
	first, err := merger.MergeResponsesReadOnly(shipped, HistoryResponseFilter{Windows: map[SessionRef][]HistoryWindow{refA: window}})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Responses) != 1 || len(first.Responses[refA]) != 1 || first.Buckets != nil {
		t.Fatalf("filtered responses = %#v, buckets = %d", first.Responses, len(first.Buckets))
	}
	if first.Stats.Rows != 24 {
		t.Fatalf("compact global dedup rows = %d, want 24", first.Stats.Rows)
	}
	if store.loads != 23 || store.roots != 1 {
		t.Fatalf("filtered response merge loads=%d roots=%d, want one full pass under one root", store.loads, store.roots)
	}
	data, err := json.Marshal(first)
	if err != nil || strings.Contains(string(data), "Responses") {
		t.Fatalf("exact responses entered merge JSON: %s, %v", data, err)
	}
	second, err := merger.MergeResponsesReadOnly(shipped, HistoryResponseFilter{Windows: map[SessionRef][]HistoryWindow{refB: window}})
	if err != nil {
		t.Fatal(err)
	}
	if second.Stats.CacheHit || len(second.Responses) != 1 || len(second.Responses[refB]) != 1 || second.Buckets != nil {
		t.Fatalf("changed filter reused the wrong response cache: %#v", second)
	}
	if store.loads != 46 || store.roots != 2 {
		t.Fatalf("changed response filter loads=%d roots=%d, want 46 loads under two roots", store.loads, store.roots)
	}
	cached, err := merger.MergeResponsesReadOnly(shipped, HistoryResponseFilter{Windows: map[SessionRef][]HistoryWindow{refB: window}})
	if err != nil || !cached.Stats.CacheHit || len(cached.Responses[refB]) != 1 || cached.Buckets != nil {
		t.Fatalf("same filter did not reuse its own cache: %#v, %v", cached, err)
	}
	if store.loads != 46 || store.roots != 3 {
		t.Fatalf("cached response filter loads=%d roots=%d, want no new loads and one root", store.loads, store.roots)
	}
	emptyFilter := HistoryResponseFilter{Windows: map[SessionRef][]HistoryWindow{}}
	empty, err := merger.MergeResponsesReadOnly(shipped, emptyFilter)
	if err != nil || empty.Stats.CacheHit || len(empty.Responses) != 0 || empty.Buckets != nil {
		t.Fatalf("empty response merge = %#v, %v", empty, err)
	}
	if store.loads != 69 || store.roots != 4 {
		t.Fatalf("empty response filter loads=%d roots=%d, want 69 loads under four roots", store.loads, store.roots)
	}
	cachedEmpty, err := merger.MergeResponsesReadOnly(shipped, emptyFilter)
	if err != nil || !cachedEmpty.Stats.CacheHit || len(cachedEmpty.Responses) != 0 || cachedEmpty.Buckets != nil {
		t.Fatalf("empty response cache = %#v, %v", cachedEmpty, err)
	}
	if store.loads != 69 || store.roots != 5 {
		t.Fatalf("cached empty filter loads=%d roots=%d, want no new loads and one root", store.loads, store.roots)
	}
	full, err := merger.Merge(shipped)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := NewHistoryMerger(store).Merge(shipped)
	if err != nil || len(full.Buckets) == 0 || !reflect.DeepEqual(full.Buckets, fresh.Buckets) {
		t.Fatalf("empty response cache poisoned full merge: full=%#v fresh=%#v, %v", full.Buckets, fresh.Buckets, err)
	}
	reverse := NewHistoryMerger(store)
	if _, err := reverse.Merge(shipped); err != nil {
		t.Fatal(err)
	}
	emptyAfterFull, err := reverse.MergeResponsesReadOnly(shipped, emptyFilter)
	if err != nil || emptyAfterFull.Stats.CacheHit || len(emptyAfterFull.Responses) != 0 || emptyAfterFull.Buckets != nil {
		t.Fatalf("full cache leaked into empty response merge: %#v, %v", emptyAfterFull, err)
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
	if !got.Stats.Pending || !got.Stats.CacheHit || !reflect.DeepEqual(got.Buckets, before.Buckets) || !reflect.DeepEqual(got.Responses, before.Responses) || got.Stats.Rows != before.Stats.Rows {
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

func TestHistoryMergeExposesCapacitySubset(t *testing.T) {
	store := historyTestStore(t)
	index := usagecache.HistoryIndex{Revision: 1, Full: true, UnindexedFiles: 3, Files: map[string]usagecache.HistoryFile{}}
	if err := store.SaveIndex(index); err != nil {
		t.Fatal(err)
	}
	merger := NewHistoryMerger(store)
	merged, err := merger.Merge(shipped)
	if err != nil || !merged.Stats.Full || merged.Stats.UnindexedFiles != 3 || merged.Stats.Pending {
		t.Fatalf("full-history status = %+v, %v", merged.Stats, err)
	}
	cached, err := merger.Merge(shipped)
	if err != nil || !cached.Stats.CacheHit || !cached.Stats.Full || cached.Stats.UnindexedFiles != 3 {
		t.Fatalf("capacity cache hit = %+v, %v", cached.Stats, err)
	}
	index.Pending = true
	if err := store.SaveIndex(index); err != nil {
		t.Fatal(err)
	}
	pending, err := merger.Merge(shipped)
	if err != nil || !pending.Stats.Pending || !pending.Stats.Full || pending.Stats.UnindexedFiles != 3 || !pending.Stats.CacheHit {
		t.Fatalf("pending capacity status = %+v, %v", pending.Stats, err)
	}
}

func TestHistoryMergePreservesRecordedCostAndRepricesMissingCost(t *testing.T) {
	store := historyTestStore(t)
	record := mergeRecord("/work/recorded.jsonl", "pi", "session", "claude-sonnet-5-5", 1, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano(), 1_000_000)
	recorded := 0.0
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
	if err != nil || len(merged.Buckets) != 1 || merged.Buckets[0].Counts.Cost == nil || *merged.Buckets[0].Counts.Cost != 0 || merged.Buckets[0].CostKind != "provider-billed" {
		t.Fatalf("recorded provider cost = %+v, %v", merged.Buckets, err)
	}
	recorded = 0.01
	record.Rows[0].Cost, record.Rows[0].CostKind = &recorded, 1
	if err := store.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 2, Files: map[string]usagecache.HistoryFile{record.Path: record.File}}); err != nil {
		t.Fatal(err)
	}
	merged, err = merger.Merge(shipped)
	if err != nil || len(merged.Buckets) != 1 || merged.Buckets[0].Counts.Cost == nil || *merged.Buckets[0].Counts.Cost != 0.01 || merged.Buckets[0].CostKind != "catalog estimate" {
		t.Fatalf("recorded catalog estimate = %+v, %v", merged.Buckets, err)
	}
	record.Rows[0].Cost, record.Rows[0].CostKind = nil, 0
	if err := store.SaveRecord(record); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 3, Files: map[string]usagecache.HistoryFile{record.Path: record.File}}); err != nil {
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

func TestHistoryMergeListPricesIgnoreRecordedCostAcrossCacheModes(t *testing.T) {
	store := historyTestStore(t)
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano()
	record := mergeRecord("/work/view-price.jsonl", "pi", "session", "claude-sonnet-5-5", 1, at, 1_000_000)
	recorded := 0.0
	record.Rows[0].Cost, record.Rows[0].CostKind = &recorded, 2
	// Regression for agent-message-queue-hip3i: compact response selections
	// cannot price a duplicate winner outside the response filter.
	duplicate := mergeRecord("/work/view-price-copy.jsonl", "pi", "other-session", "claude-sonnet-5-5", 1, at+1, 1_000_000)
	duplicate.Rows[0].Cost, duplicate.Rows[0].CostKind = &recorded, 2
	unique := mergeRecord("/work/view-price-unique.jsonl", "pi", "session", "claude-sonnet-5-5", 3, at+2, 500_000)
	unique.Rows[0].Cost, unique.Rows[0].CostKind = &recorded, 2
	files := map[string]usagecache.HistoryFile{}
	for _, current := range []usagecache.HistoryRecord{record, duplicate, unique} {
		if err := store.SaveRecord(current); err != nil {
			t.Fatal(err)
		}
		files[current.Path] = current.File
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
		t.Fatal(err)
	}
	merger := NewHistoryMerger(&historyCountingStore{HistoryPersistence: store, stableVersion: true})
	recordedMerge, err := merger.Merge(shipped)
	if err != nil || len(recordedMerge.Buckets) != 2 || *recordedMerge.Buckets[0].Counts.Cost != 0 || recordedMerge.Buckets[0].CostKind != "provider-billed" {
		t.Fatalf("existing merger changed its recorded-cost behavior: %+v, %v", recordedMerge, err)
	}
	view, err := merger.MergeListPrices(shipped)
	if err != nil || view.Stats.CacheHit || len(view.Buckets) != 2 || view.Responses != nil {
		t.Fatalf("list-price merge reused the recorded-cost cache or built responses: %+v, %v", view, err)
	}
	for _, bucket := range view.Buckets {
		if bucket.Session == "" || bucket.Model == "" || bucket.Counts.Cost == nil || *bucket.Counts.Cost <= 0 || bucket.CostKind != ListPrice {
			t.Fatalf("view must retain the winner and use current effective prices: %+v", bucket)
		}
	}
	if cached, err := merger.MergeListPrices(shipped); err != nil || !cached.Stats.CacheHit {
		t.Fatalf("same-mode price cache missed: %+v, %v", cached.Stats, err)
	}
	recordedAgain, err := merger.Merge(shipped)
	if err != nil || recordedAgain.Stats.CacheHit || *recordedAgain.Buckets[0].Counts.Cost != 0 || recordedAgain.Buckets[0].CostKind != "provider-billed" {
		t.Fatalf("returning to the recorded-cost merge retained view prices: %+v, %v", recordedAgain, err)
	}
	ref := SessionRef{Harness: "pi", ID: "session"}
	filter := HistoryResponseFilter{Windows: map[SessionRef][]HistoryWindow{ref: {{}}}}
	responses, err := merger.ResponsesLocked(shipped, filter)
	if err != nil || len(responses.Responses) != 1 || len(responses.Responses[ref]) != 1 {
		t.Fatalf("responses after a list-price merge = %+v, %v", responses, err)
	}
	if again, err := merger.Merge(shipped); err != nil || !again.Stats.CacheHit || !reflect.DeepEqual(again.Buckets, recordedAgain.Buckets) {
		t.Fatalf("the response read changed the last merge: %+v, %v", again, err)
	}
}

// A response that a transcript of another project repeats counts one time, in
// the conversation that a merge of all records gives it to.
func TestHistoryResponsesOfOneProjectMatchTheFullMerge(t *testing.T) {
	store := &openCountingStore{HistoryPersistence: historyTestStore(t), opened: map[string]bool{}}
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano()
	row := func(hash uint64, at int64, input int64) usagecache.HistoryRow {
		return usagecache.HistoryRow{Hash: hash, At: at, Refs: [3]uint32{0, 1, 2}, Prompt: input, Counts: [5]int64{input, 2, 0, 0, 0}}
	}
	files := map[string]usagecache.HistoryFile{}
	save := func(session string, rows ...usagecache.HistoryRow) {
		t.Helper()
		record := mergeRecord("/work/"+session+".jsonl", "claude", session, "claude-sonnet-4-6", 0, 0, 0)
		record.Rows = rows
		if err := store.SaveRecord(record); err != nil {
			t.Fatal(err)
		}
		files[record.Path] = record.File
	}
	save("mine", row(1, at, 10), row(2, at+1, 20), row(3, at+2, 30))
	save("other-later", row(2, at+5, 20), row(4, at, 40))
	save("other-earlier", row(3, at-5, 30))
	for i := range 5 {
		save("unrelated-"+strconv.Itoa(i), row(uint64(100+i), at, 50))
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
		t.Fatal(err)
	}
	merger := NewHistoryMerger(store)
	if _, err := merger.MergeListPricesLocked(shipped); err != nil {
		t.Fatal(err)
	}
	merger.Commit(1)
	for _, sessions := range [][]string{{"mine"}, {"other-later"}, {"other-earlier"}, {"mine", "other-later", "other-earlier"}} {
		filter := HistoryResponseFilter{Windows: map[SessionRef][]HistoryWindow{}}
		for _, session := range sessions {
			filter.Windows[SessionRef{Harness: "claude", ID: session}] = []HistoryWindow{{}}
		}
		want, err := NewHistoryMerger(store).MergeResponsesReadOnly(shipped, filter)
		if err != nil {
			t.Fatal(err)
		}
		clear(store.opened)
		got, err := merger.ResponsesLocked(shipped, filter)
		if err != nil || !reflect.DeepEqual(got.Responses, want.Responses) {
			t.Fatalf("%v: responses = %+v, %v\nwant %+v", sessions, got.Responses, err, want.Responses)
		}
		if len(store.opened) > 3 {
			t.Fatalf("%v: read %v, want only the holders of its rows", sessions, store.opened)
		}
	}
}

type openCountingStore struct {
	edge.HistoryPersistence
	opened map[string]bool
}

func (s *openCountingStore) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.opened[path] = true
	return s.HistoryPersistence.LoadRecord(path)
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

// Review of PR #2054: one raw session ID may occur in two harnesses.
func TestHistoryMergeKeepsHarnessInAliasResolution(t *testing.T) {
	store := historyTestStore(t)
	start := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano()
	records := []usagecache.HistoryRecord{
		mergeRecord("/work/shared-claude.jsonl", "claude", "shared", "sonnet", 41, start, 5),
		mergeRecord("/work/shared-pi.jsonl", "pi", "shared", "claude-sonnet-5-5", 42, start+1, 7),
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
		seen[bucket.Harness+"/"+bucket.Model] += bucket.Counts.In
	}
	want := map[string]int64{"claude/claude-sonnet-5-5": 5, "pi/claude-sonnet-5-5": 7}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("cross-harness alias resolution = %v, want %v; buckets=%+v", seen, want, merged.Buckets)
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
		mergeRecord("/work/unknown.jsonl", "claude", "split", "claude-opus-9-9", 8, start+6, 29),
		mergeRecord("/work/bare-sonnet.jsonl", "claude", "split", "sonnet", 9, start+2, 31),
		mergeRecord("/work/pi-bare-sonnet.jsonl", "pi", "pi-split", "sonnet", 10, start+3, 37),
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
	for _, bucket := range merged.Buckets {
		unpriced := map[string]int64{"claude-sonnet": 15, "claude-opus-9-9": 31}[bucket.Model]
		if bucket.Harness == "claude" && bucket.Model == "claude-sonnet" {
			unpriced = 7
		}
		if unpriced != 0 && (bucket.Counts.Cost != nil || bucket.Counts.Unpriced != unpriced) {
			t.Fatalf("unknown full model was renamed and priced: %+v", bucket)
		}
	}
	for _, tc := range []struct {
		key   string
		total int64
	}{
		{"split/claude/claude-sonnet", 5},
		{"pi-split/pi/claude-sonnet", 13},
		{"split/claude/claude-sonnet-5-5", 38},
		{"pi-split/pi/claude-sonnet-5-5", 54},
		{"split/claude/claude-opus-4-5", 42},
		{"split/claude/gpt-default", 11},
		{"split/claude/claude-opus-9-9", 29},
	} {
		if seen[tc.key] != tc.total {
			t.Errorf("%s = %d, want %d; all=%v", tc.key, seen[tc.key], tc.total, seen)
		}
	}
}

// Regression for agent-message-queue-2677: streaming Bloom + partitioned merge
// must preserve exact dedup winners, post-dedup alias resolution, unique row
// counts, and list/recorded costs across both candidate and bare-alias caps.
func TestHistoryMergeStreamingMatchesPartitionedAndBareOverflow(t *testing.T) {
	store := historyTestStore(t)
	start := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano()

	// Build two files with 33,000 overlapping hashes (> historyMaxDupCandidates)
	// plus 17,000 unique bare-alias rows (> historyMaxBareBuffer), and verify
	// a losing duplicate's model cannot win session family resolution.
	const dupCount = historyMaxDupCandidates + 256
	const bareCount = historyMaxBareBuffer + 128

	recA := usagecache.HistoryRecord{
		Path:        "/work/a.jsonl",
		Fingerprint: "fp-a",
		File:        usagecache.HistoryFile{Harness: "claude", Session: "s1", Cwd: "/work/demo", Fingerprint: "fp-a", Cursor: usagecache.HistoryCursor{Size: 1, Offset: 1}},
		Strings:     []string{"s1", "/work/demo", "claude-opus-4-5", "claude-opus-5-5", "opus"},
		Rows:        make([]usagecache.HistoryRow, 0, dupCount+bareCount+1),
	}
	recB := usagecache.HistoryRecord{
		Path:        "/work/b.jsonl",
		Fingerprint: "fp-b",
		File:        usagecache.HistoryFile{Harness: "claude", Session: "s1", Cwd: "/work/demo", Fingerprint: "fp-b", Cursor: usagecache.HistoryCursor{Size: 1, Offset: 1}},
		Strings:     []string{"s1", "/work/demo", "claude-opus-4-5", "claude-opus-5-5", "opus"},
		Rows:        make([]usagecache.HistoryRow, 0, dupCount+1),
	}
	// Hash 1: recA has claude-opus-5-5 at start+1000 (loses), recB has claude-opus-4-5 at start+2000 (wins).
	// Bare "opus" rows in s1 must resolve to claude-opus-4-5, NOT the losing claude-opus-5-5.
	recA.Rows = append(recA.Rows, usagecache.HistoryRow{
		Hash: 1, At: start + 1000, Refs: [3]uint32{0, 1, 3}, Prompt: 100, Counts: [5]int64{100, 10, 0, 0, 0},
	})
	recorded := 0.125
	recB.Rows = append(recB.Rows, usagecache.HistoryRow{
		Hash: 1, At: start + 2000, Refs: [3]uint32{0, 1, 2}, Prompt: 200, Counts: [5]int64{200, 20, 0, 0, 0},
		Cost: &recorded, CostKind: 2,
	})
	for i := 0; i < dupCount; i++ {
		// Use k*historyMaxPartitionMod strided hashes to verify splitmix64
		// partitioning distributes aligned hashes without exceeding the hard cap.
		h := uint64(i+1) * historyMaxPartitionMod
		// Equal-time tie goes to greater path (/work/b.jsonl) on even i; newer time in /work/a.jsonl on odd i.
		atA := start + int64(i)
		atB := atA
		if i%2 == 1 {
			atA = atB + 1
		}
		recA.Rows = append(recA.Rows, usagecache.HistoryRow{
			Hash: h, At: atA, Refs: [3]uint32{0, 1, 2}, Prompt: 10, Counts: [5]int64{10, 1, 0, 0, 0},
		})
		recB.Rows = append(recB.Rows, usagecache.HistoryRow{
			Hash: h, At: atB, Refs: [3]uint32{0, 1, 2}, Prompt: 20, Counts: [5]int64{20, 2, 0, 0, 0},
		})
	}
	for i := 0; i < bareCount; i++ {
		h := uint64(1<<40) + uint64(i)
		recA.Rows = append(recA.Rows, usagecache.HistoryRow{
			Hash: h, At: start + 50, Refs: [3]uint32{0, 1, 4}, Prompt: 5, Counts: [5]int64{5, 1, 0, 0, 0},
		})
	}
	for _, rec := range []usagecache.HistoryRecord{recA, recB} {
		if err := store.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{
		Revision: 1,
		Files:    map[string]usagecache.HistoryFile{recA.Path: recA.File, recB.Path: recB.File},
	}); err != nil {
		t.Fatal(err)
	}

	wantRows := 1 + dupCount + bareCount
	// Even i (dupCount/2): recB wins with In=20; odd i (dupCount/2): recA wins with In=10; bareCount: In=5.
	wantListIn := int64(dupCount/2)*20 + int64(dupCount/2)*10 + int64(bareCount)*5
	merger := NewHistoryMerger(store)
	recordedMerge, err := merger.Merge(shipped)
	if err != nil {
		t.Fatal(err)
	}
	if recordedMerge.Stats.Rows != wantRows {
		t.Fatalf("unique rows = %d, want %d", recordedMerge.Stats.Rows, wantRows)
	}
	if len(recordedMerge.Buckets) != 2 {
		t.Fatalf("recorded buckets = %d, want 2 (list-price + provider-billed): %+v", len(recordedMerge.Buckets), recordedMerge.Buckets)
	}
	var gotProvider, gotList *HistoryBucket
	for i := range recordedMerge.Buckets {
		b := &recordedMerge.Buckets[i]
		if b.Model != "claude-opus-4-5" {
			t.Fatalf("alias resolved to losing duplicate or wrong model: %+v", *b)
		}
		switch b.CostKind {
		case "provider-billed":
			gotProvider = b
		case ListPrice:
			gotList = b
		}
	}
	if gotProvider == nil || gotProvider.Counts.In != 200 || gotProvider.Counts.Cost == nil || math.Abs(*gotProvider.Counts.Cost-0.125) > 1e-12 {
		t.Fatalf("provider bucket = %+v", gotProvider)
	}
	if gotList == nil || gotList.Counts.In != wantListIn {
		t.Fatalf("list bucket = %+v, want In=%d", gotList, wantListIn)
	}

	listMerge, err := merger.MergeListPrices(shipped)
	if err != nil {
		t.Fatal(err)
	}
	if listMerge.Stats.Rows != wantRows || len(listMerge.Buckets) != 1 {
		t.Fatalf("list-price merge = %+v (rows=%d)", listMerge.Buckets, listMerge.Stats.Rows)
	}
	if listMerge.Buckets[0].Counts.In != wantListIn+200 || listMerge.Buckets[0].Model != "claude-opus-4-5" {
		t.Fatalf("list-price bucket = %+v, want In=%d model=claude-opus-4-5", listMerge.Buckets[0], wantListIn+200)
	}
}

type mutatingHistoryStore struct {
	edge.HistoryPersistence
	mutatePath string
	loads      int
}

func (s *mutatingHistoryStore) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	rec, ok, err := s.HistoryPersistence.LoadRecord(path)
	if err != nil || !ok || path != s.mutatePath {
		return rec, ok, err
	}
	s.loads++
	if s.loads == 2 && len(rec.Rows) > 0 {
		rec.Rows[0].Counts[0] += 999
	}
	return rec, ok, nil
}

// Regression for agent-message-queue-2677: multi-pass merge must fail closed
// when the history lock is busy or a record mutates between passes.
func TestHistoryMergeFailsClosedOnBusyLockAndMidMergeMutation(t *testing.T) {
	store := historyTestStore(t)
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano()
	rec := mergeRecord("/work/a.jsonl", "claude", "s1", "claude-sonnet-4-6", 7, at, 100)
	if err := store.SaveRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveIndex(usagecache.HistoryIndex{
		Revision: 1,
		Files:    map[string]usagecache.HistoryFile{rec.Path: rec.File},
	}); err != nil {
		t.Fatal(err)
	}

	release, locked, err := store.TryLock()
	if err != nil || !locked {
		t.Fatalf("TryLock = %v, %v", locked, err)
	}
	_, busyErr := NewHistoryMerger(store).Merge(shipped)
	release()
	if !errors.Is(busyErr, ErrHistoryBusy) {
		t.Fatalf("busy merge err = %v, want ErrHistoryBusy", busyErr)
	}

	mut := &mutatingHistoryStore{HistoryPersistence: store, mutatePath: rec.Path}
	if _, err := NewHistoryMerger(mut).Merge(shipped); err == nil || !strings.Contains(err.Error(), "changed during merge") {
		t.Fatalf("mid-merge mutation err = %v, want changed-during-merge refusal", err)
	}
}
