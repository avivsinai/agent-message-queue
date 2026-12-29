package usage

import (
	"errors"
	"io/fs"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type historyCountingStore struct {
	edge.HistoryPersistence
	loads         int
	roots         int
	stableVersion bool
}

func (s *historyCountingStore) OpenRecordRoot() (edge.HistoryPersistence, func(), error) {
	s.roots++
	return s, func() {}, nil
}

func (s *historyCountingStore) VersionRecord(path string) (edge.HistoryRecordVersion, error) {
	// Model same-open presence where the platform version stub has no identity fields.
	_, _, statErr := s.StatRecord(path)
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return edge.HistoryRecordVersion{}, statErr
	}
	v, err := s.HistoryPersistence.(edge.HistoryRecordVersioner).VersionRecord(path)
	v.Present = statErr == nil
	v.Versioned = s.stableVersion
	return v, err
}

func (s *historyCountingStore) LoadRecordVersion(path string) (edge.HistoryRecord, bool, edge.HistoryRecordVersion, error) {
	s.loads++
	if loader, ok := s.HistoryPersistence.(interface {
		LoadRecordVersion(string) (edge.HistoryRecord, bool, edge.HistoryRecordVersion, error)
	}); ok {
		record, found, version, err := loader.LoadRecordVersion(path)
		version.Present = found
		version.Versioned = s.stableVersion
		return record, found, version, err
	}
	record, found, err := s.HistoryPersistence.LoadRecord(path)
	version, versionErr := s.VersionRecord(path)
	if err == nil {
		err = versionErr
	}
	return record, found, version, err
}

func (s *historyCountingStore) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.loads++
	return s.HistoryPersistence.LoadRecord(path)
}

// Regression for agent-message-queue-mxqh: partition fallback must skip
// records that have no duplicate candidates in the requested hash partition.
func TestHistoryMergePartitionFallbackSkipsUnrelatedRecords(t *testing.T) {
	for _, test := range []struct {
		name   string
		stable bool
		loads  int
	}{{"unstable version", false, 18}, {"stable version", true, 14}} {
		t.Run(test.name, func(t *testing.T) { testHistoryMergePartitionLoadCount(t, test.stable, test.loads) })
	}
}

func testHistoryMergePartitionLoadCount(t *testing.T, stable bool, want int) {
	base := historyTestStore(t)
	store := &historyCountingStore{HistoryPersistence: base, stableVersion: stable}
	start := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC).UnixNano()
	recA := usagecache.HistoryRecord{Path: "/work/a.jsonl", Fingerprint: "a",
		File:    usagecache.HistoryFile{Harness: "claude", Session: "s1", Cwd: "/work", Fingerprint: "a", Cursor: usagecache.HistoryCursor{Size: 1, Offset: 1}},
		Strings: []string{"s1", "/work", "claude-opus-4-5"}, Rows: make([]usagecache.HistoryRow, 0, historyMaxDupCandidates+1)}
	recB := recA
	recB.Path, recB.Fingerprint, recB.File.Fingerprint = "/work/b.jsonl", "b", "b"
	recB.Rows = make([]usagecache.HistoryRow, 0, historyMaxDupCandidates+1)
	for i := 0; i <= historyMaxDupCandidates; i++ {
		h := uint64(i+1) * historyMaxPartitionMod
		recA.Rows = append(recA.Rows, usagecache.HistoryRow{Hash: h, At: start, Refs: [3]uint32{0, 1, 2}, Counts: [5]int64{1, 1, 0, 0, 0}})
		recB.Rows = append(recB.Rows, usagecache.HistoryRow{Hash: h, At: start, Refs: [3]uint32{0, 1, 2}, Counts: [5]int64{2, 1, 0, 0, 0}})
	}
	unrelated := mergeRecord("/work/unrelated.jsonl", "claude", "other", "claude-opus-4-5", ^uint64(0), start, 3)
	files := map[string]usagecache.HistoryFile{recA.Path: recA.File, recB.Path: recB.File, unrelated.Path: unrelated.File}
	for _, rec := range []usagecache.HistoryRecord{recA, recB, unrelated} {
		if err := base.SaveRecord(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := base.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
		t.Fatal(err)
	}

	merged, err := NewHistoryMerger(store).MergeListPrices(shipped)
	if err != nil {
		t.Fatal(err)
	}
	if len(merged.Buckets) != 2 || merged.Stats.Rows != historyMaxDupCandidates+2 || merged.Buckets[0].Counts.In+merged.Buckets[1].Counts.In != int64(2*(historyMaxDupCandidates+1))+3 {
		t.Fatalf("merge = %+v", merged.Buckets)
	}
	// Two primary scans plus four partition scans of the two duplicate files
	// are expected. The unrelated file must not be read by any partition scan.
	if store.loads != want {
		t.Fatalf("LoadRecord calls = %d, want %d (baseline was 18)", store.loads, want)
	}
}
