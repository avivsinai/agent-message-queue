package usage

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

type r2Store struct {
	edge.HistoryPersistence
	loads  int
	victim string
	dir    string
}

func (s *r2Store) VersionRecord(path string) (edge.HistoryRecordVersion, error) {
	return s.HistoryPersistence.(edge.HistoryRecordVersioner).VersionRecord(path)
}

func (s *r2Store) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.loads++
	if s.loads == 7 && s.victim == "replacement" {
		key := "/work/unrelated.jsonl"
		path := filepath.Join(s.dir, "history-v1", fmt.Sprintf("%x.json", sha256.Sum256([]byte(key))))
		info, err := os.Stat(path)
		if err != nil {
			panic(err)
		}
		rec, _, err := s.HistoryPersistence.LoadRecord(key)
		if err != nil {
			panic(err)
		}
		rec.Rows[0].Counts[0] = 9
		if err = s.SaveRecord(rec); err != nil {
			panic(err)
		}
		if err = os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			panic(err)
		}
		size, mt, err := s.StatRecord(key)
		if err != nil || size != info.Size() || mt != info.ModTime().UnixNano() {
			panic("bad fixture")
		}
	}
	return s.HistoryPersistence.LoadRecord(path)
}

// Regression for agent-message-queue-mxqh: partition scans must preserve
// record identity while skipping unrelated records.
func TestHistoryMergePartitionChecksSkippedRecordIdentity(t *testing.T) {
	for _, victim := range []string{"absent", "replacement"} {
		t.Run(victim, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "usage")
			root, e := usagecache.New(dir)
			if e != nil {
				t.Fatal(e)
			}
			base, e := root.History()
			if e != nil {
				t.Fatal(e)
			}
			store := &r2Store{HistoryPersistence: base, victim: victim, dir: dir}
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
				if victim == "absent" && rec.Path == unrelated.Path {
					continue
				}
				if err := base.SaveRecord(rec); err != nil {
					t.Fatal(err)
				}
			}
			if err := base.SaveIndex(usagecache.HistoryIndex{Revision: 1, Files: files}); err != nil {
				t.Fatal(err)
			}
			merged, err := NewHistoryMerger(store).MergeListPrices(shipped)
			if victim == "absent" && err != nil {
				t.Fatal(err)
			}
			if victim == "replacement" && (err == nil || !strings.Contains(err.Error(), "history records changed during merge")) {
				t.Fatalf("error = %v, inputs=%+v", err, merged.Buckets)
			}
		})
	}
}
