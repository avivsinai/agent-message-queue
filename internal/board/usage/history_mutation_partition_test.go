package usage

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type review2363Store struct {
	edge.HistoryPersistence
	loads   int
	victim  string
	mutated bool
}

func (s *review2363Store) VersionRecord(path string) (edge.HistoryRecordVersion, error) {
	return s.HistoryPersistence.(edge.HistoryRecordVersioner).VersionRecord(path)
}

func (s *review2363Store) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.loads++
	if s.loads == 7 && !s.mutated {
		s.mutated = true
		if err := s.SetAsideRecord(s.victim); err != nil {
			panic(err)
		}
	}
	return s.HistoryPersistence.LoadRecord(path)
}

// Regression for agent-message-queue-mxqh: partition scans must preserve
// record identity while skipping unrelated records.
func TestHistoryMergePartitionRejectsRemovedRecords(t *testing.T) {
	for _, victim := range []string{"/work/b.jsonl", "/work/unrelated.jsonl"} {
		t.Run(victim, func(t *testing.T) {
			base := historyTestStore(t)
			store := &review2363Store{HistoryPersistence: base, victim: victim}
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
			recB.File.Missing = true
			unrelated.File.Missing = true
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
			if !store.mutated {
				t.Fatalf("fixture did not mutate; loads=%d", store.loads)
			}
			if err == nil {
				var n int64
				for _, b := range merged.Buckets {
					n += b.Counts.In
				}
				t.Errorf("record removed after pass 2; merge succeeded with %d inputs, prior total %d", n, 2*(historyMaxDupCandidates+1)+3)
			} else if !strings.Contains(err.Error(), "history records changed during merge") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}
