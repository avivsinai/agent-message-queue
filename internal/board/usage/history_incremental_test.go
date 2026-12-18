package usage

import (
	"fmt"
	"sync"
	"testing"
	"time"

	edge "github.com/avivsinai/agent-message-queue/usage/edge"
)

// TestHistoryIncrementalMatchesFullView protects the incremental contract: the
// view an incremental pass publishes is byte-identical to a fresh full merge.
// Each step also states whether preparation must take the incremental path, so
// a row cannot pass only because preparation refused.
func TestHistoryIncrementalMatchesFullView(t *testing.T) {
	at := time.Date(2026, 12, 16, 10, 20, 0, 0, time.UTC).UnixNano()
	row := func(hash uint64, at int64, line int64, input int64) edge.HistoryRow {
		return edge.HistoryRow{Hash: hash, At: at, Line: line, Refs: [3]uint32{0, 1, 2}, Prompt: input, Counts: [5]int64{input, 2, 0, 0, 0}}
	}
	type step struct {
		name   string
		change func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord)
		fast   bool
	}
	cases := []struct {
		name    string
		initial []edge.HistoryRecord
		steps   []step
		// fullRuns repeats the fresh full merge; every run must match.
		fullRuns int
		// wantCost, when set, is the total cost every step's view must show.
		wantCost float64
	}{
		{
			// Lead ruling on #2685: a full merge added bucket costs in duplicate
			// resolution order, which follows map iteration, so two full merges
			// of one priced store could encode different bytes.
			name: "priced rows resolved as duplicates",
			initial: func() []edge.HistoryRecord {
				var out []edge.HistoryRecord
				for _, path := range []string{"/work/p1.jsonl", "/work/p2.jsonl"} {
					rec := mergeRecord(path, "pi", "priced", "gpt-5.5", 1, at, 1)
					rec.Rows = nil
					for i := int64(1); i <= 40; i++ {
						in := 1000 + i*7919%9973
						rec.Rows = append(rec.Rows, edge.HistoryRow{Hash: uint64(i), At: at + i, Line: i, Refs: [3]uint32{0, 1, 2},
							Prompt: in, Counts: [5]int64{in, i * 37, i * 101, 0, 0}})
					}
					out = append(out, rec)
				}
				return append(out, mergeRecord("/work/q.jsonl", "pi", "other", "gpt-5.5", 100, at, 1234))
			}(),
			fullRuns: 8,
			steps: []step{
				{name: "unrelated priced record changes", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					q := records["/work/q.jsonl"]
					q.Rows[0].Counts[0] = 4321
					save(*q)
				}},
				// Review finding (round 2, item 5): a record that holds a
				// repeated row selects the other holders instead of refusing.
				{name: "record holding duplicates gains a row", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					p1 := records["/work/p1.jsonl"]
					p1.Rows = append(p1.Rows, row(500, at+500, 41, 77))
					save(*p1)
				}},
				{name: "new row repeats a known duplicate", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					q := records["/work/q.jsonl"]
					q.Rows = append(q.Rows, row(5, at+900, 1, 66))
					save(*q)
				}},
			},
		},
		{
			// Review finding (round 2, item 1): a finite row cost of 2^32
			// dollars or more must sum exactly, not become infinite.
			name: "row costs above 2^32 dollars",
			initial: func() []edge.HistoryRecord {
				big := mergeRecord("/work/big.jsonl", "pi", "big", "gpt-5.5", 1, at, 1)
				big.Rows = []edge.HistoryRow{
					{Hash: 1, At: at, Line: 1, Refs: [3]uint32{0, 1, 2}, Prompt: 2e15, Counts: [5]int64{2e15, 0, 0, 0, 0}},
					{Hash: 2, At: at + 1, Line: 2, Refs: [3]uint32{0, 1, 2}, Prompt: 3e15, Counts: [5]int64{3e15, 0, 0, 0, 0}},
				}
				return []edge.HistoryRecord{big, mergeRecord("/work/o.jsonl", "claude", "other", "claude-sonnet-4-6", 9, at, 10)}
			}(),
			// Over the 272,000-token prompt tier, input costs $10 per million
			// tokens: 2e10 + 3e10 dollars.
			wantCost: 5e10,
			steps: []step{{name: "unrelated record changes", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
				o := records["/work/o.jsonl"]
				o.Rows[0].Counts[0] = 11
				save(*o)
			}}},
		},
		{
			// Review finding (round 2, item 4): an armed selection over the
			// bare-alias buffer limit falls back inside MergeListPrices.
			name: "selection over the bare-alias limit",
			initial: func() []edge.HistoryRecord {
				c := mergeRecord("/work/c.jsonl", "claude", "session-a", "sonnet", 1, at, 1)
				c.Rows = nil
				for i := int64(1); i <= historyMaxBareBuffer+8; i++ {
					c.Rows = append(c.Rows, row(uint64(i), at+i, i, 1))
				}
				return []edge.HistoryRecord{c, mergeRecord("/work/a.jsonl", "claude", "session-a", "claude-sonnet-4-5", 1<<40, at, 20)}
			}(),
			steps: []step{{name: "row appended", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
				c := records["/work/c.jsonl"]
				c.Rows = append(c.Rows, row(1<<41, at+1<<20, historyMaxBareBuffer+9, 3))
				save(*c)
			}}},
		},
		{
			// Review finding (round 2, item 7): the count of changed records
			// does not force a full merge.
			name: "many changed records",
			initial: func() []edge.HistoryRecord {
				var out []edge.HistoryRecord
				for i := uint64(1); i <= 201; i++ {
					out = append(out, mergeRecord(fmt.Sprintf("/work/r%03d.jsonl", i), "claude", fmt.Sprintf("s%03d", i), "claude-sonnet-4-6", i, at, 10))
				}
				return out
			}(),
			steps: []step{{name: "every record changes", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
				var changed []edge.HistoryRecord
				for _, record := range records {
					record.Rows[0].Counts[0]++
					changed = append(changed, *record)
				}
				save(changed...)
			}}},
		},
		{
			// Review finding (round 2, item 7): the count of consecutive
			// incremental passes does not force a full merge.
			name:    "many consecutive passes",
			initial: []edge.HistoryRecord{mergeRecord("/work/a.jsonl", "claude", "s1", "claude-sonnet-4-6", 1, at, 20)},
			steps: func() []step {
				var steps []step
				for pass := int64(1); pass <= 37; pass++ {
					steps = append(steps, step{name: fmt.Sprintf("pass %d", pass), fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
						a := records["/work/a.jsonl"]
						a.Rows = append(a.Rows, row(uint64(1000+pass), at+pass, pass, 1))
						save(*a)
					}})
				}
				return steps
			}(),
		},
		{
			// Review finding (NO-GO blocker 1): a subagent record carries its
			// parent's session, so a new record must recompute that session.
			name: "new record in an existing session",
			initial: []edge.HistoryRecord{
				mergeRecord("/work/a.jsonl", "claude", "s1", "claude-sonnet-4-6", 1, at, 20),
				mergeRecord("/work/b.jsonl", "claude", "s2", "claude-sonnet-4-6", 2, at, 30),
			},
			steps: []step{{name: "subagent record", fast: true, change: func(save func(...edge.HistoryRecord), _ map[string]*edge.HistoryRecord) {
				save(mergeRecord("/work/s1-agent.jsonl", "claude", "s1", "claude-sonnet-4-6", 3, at+1, 40))
			}}},
		},
		{
			name: "changed record gains another record's session",
			initial: []edge.HistoryRecord{
				mergeRecord("/work/a.jsonl", "claude", "s1", "claude-sonnet-4-6", 1, at, 20),
				mergeRecord("/work/z.jsonl", "claude", "s9", "claude-sonnet-4-6", 2, at+1, 30),
			},
			steps: []step{{name: "foreign session row", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
				a := records["/work/a.jsonl"]
				a.Strings = append(a.Strings, "s9")
				extra := row(9, at+2, 2, 5)
				extra.Refs[0] = 3
				a.Rows = append(a.Rows, extra)
				save(*a)
			}}},
		},
		{
			// Review finding (NO-GO blocker 2): rows added by an incremental
			// pass must be known to the next pass's duplicate guard.
			name: "duplicate of a row added incrementally",
			initial: []edge.HistoryRecord{
				mergeRecord("/work/a.jsonl", "claude", "s1", "claude-sonnet-4-6", 1, at, 20),
				mergeRecord("/work/b.jsonl", "claude", "s2", "claude-sonnet-4-6", 2, at, 30),
			},
			steps: []step{
				{name: "append row 99", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					a := records["/work/a.jsonl"]
					a.Rows = append(a.Rows, row(99, at+5, 2, 50))
					save(*a)
				}},
				{name: "new record repeats row 99", fast: false, change: func(save func(...edge.HistoryRecord), _ map[string]*edge.HistoryRecord) {
					d := mergeRecord("/work/d.jsonl", "claude", "s3", "claude-sonnet-4-6", 99, at+6, 50)
					d.Rows[0].Line = 1
					save(d)
				}},
			},
		},
		{
			// Review finding (NO-GO blocker 3): duplicate candidates beyond the
			// in-memory limit must not leave the duplicate guard empty.
			name: "duplicate candidates overflow",
			initial: func() []edge.HistoryRecord {
				a := mergeRecord("/work/a.jsonl", "claude", "s1", "claude-sonnet-4-6", 1, at, 1)
				b := mergeRecord("/work/b.jsonl", "claude", "s2", "claude-sonnet-4-6", 1, at+1, 1)
				a.Rows, b.Rows = nil, nil
				for i := uint64(1); i <= historyMaxDupCandidates+10; i++ {
					a.Rows = append(a.Rows, row(i, at, int64(i), 1))
					b.Rows = append(b.Rows, row(i, at+1, int64(i), 1))
				}
				return []edge.HistoryRecord{a, b}
			}(),
			steps: []step{{name: "one count changes", fast: false, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
				a := records["/work/a.jsonl"]
				a.Rows[0].Counts[0] = 7
				save(*a)
			}}},
		},
		{
			name: "rewritten record drops a duplicate winner",
			initial: func() []edge.HistoryRecord {
				a := mergeRecord("/work/a.jsonl", "claude", "s1", "claude-sonnet-4-6", 1, at, 20)
				a.Rows = append(a.Rows, row(42, at+5, 2, 9))
				return []edge.HistoryRecord{a, mergeRecord("/work/x.jsonl", "pi", "sx", "gpt-5.5", 42, at+1, 30)}
			}(),
			steps: []step{{name: "winner removed", fast: false, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
				a := records["/work/a.jsonl"]
				a.Rows = a.Rows[:1]
				save(*a)
			}}},
		},
		{
			name: "shared sessions, bare aliases, and fallbacks",
			initial: func() []edge.HistoryRecord {
				// A second record in the same session and a bare alias must be
				// recomputed together with the changed record.
				c := mergeRecord("/work/c.jsonl", "claude", "session-a", "claude-sonnet-4-5", 3, at+2, 40)
				c.Strings[2] = "sonnet"
				return []edge.HistoryRecord{
					mergeRecord("/work/a.jsonl", "claude", "session-a", "claude-sonnet-4-6", 1, at, 20),
					mergeRecord("/work/b.jsonl", "pi", "session-b", "gpt-5.5", 2, at+1, 30), c,
				}
			}(),
			steps: []step{
				{name: "late count in a shared session", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					a := records["/work/a.jsonl"]
					a.Rows[0].Counts[0] = 200
					save(*a)
				}},
				{name: "second consecutive incremental pass", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					b := records["/work/b.jsonl"]
					b.Rows[0].Counts[0] = 300
					save(*b)
				}},
				{name: "new record", fast: true, change: func(save func(...edge.HistoryRecord), _ map[string]*edge.HistoryRecord) {
					save(mergeRecord("/work/d.jsonl", "claude", "session-d", "claude-opus-4-6", 4, at+3, 50))
				}},
				{name: "cross-record duplicate", fast: false, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					d := records["/work/d.jsonl"]
					d.Rows[0].Hash, d.Rows[0].At, d.Rows[0].Line = 1, at+1, 1
					save(*d)
				}},
				{name: "increment after duplicate fallback", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					b := records["/work/b.jsonl"]
					b.Rows[0].Counts[0] = 400
					save(*b)
				}},
				{name: "fingerprint change", fast: false, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					a := records["/work/a.jsonl"]
					a.File.Fingerprint = "changed"
					a.Fingerprint = a.File.Fingerprint
					save(*a)
				}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := historyTestStore(t)
			files := map[string]edge.HistoryFile{}
			records := map[string]*edge.HistoryRecord{}
			revision := uint64(0)
			save := func(changed ...edge.HistoryRecord) {
				t.Helper()
				// Collector ordering saves the compact record before the index
				// metadata; the record body omits RecordSize and RecordMtimeNS.
				// Records save in parallel: each write syncs to disk.
				type stat struct {
					size, mtime int64
					err         error
				}
				stats := make([]stat, len(changed))
				var wg sync.WaitGroup
				for i := range changed {
					changed[i].Schema = 1
					wg.Add(1)
					go func() {
						defer wg.Done()
						if stats[i].err = store.SaveRecord(changed[i]); stats[i].err == nil {
							stats[i].size, stats[i].mtime, stats[i].err = store.StatRecord(changed[i].Path)
						}
					}()
				}
				wg.Wait()
				for i, record := range changed {
					if stats[i].err != nil {
						t.Fatal(stats[i].err)
					}
					file := record.File
					file.RecordSize, file.RecordMtimeNS = stats[i].size, stats[i].mtime
					files[record.Path] = file
					kept := record
					records[record.Path] = &kept
				}
				revision++
				if err := store.SaveIndex(edge.HistoryIndex{Revision: revision, Files: files}); err != nil {
					t.Fatal(err)
				}
			}
			save(tc.initial...)
			merger := NewHistoryMerger(store)
			previous, err := merger.MergeListPrices(shipped)
			if err != nil {
				t.Fatal(err)
			}
			merger.Commit(previous.Stats.Revision)
			for _, st := range tc.steps {
				st.change(save, records)
				fast, err := merger.PrepareIncrementalListPrices(shipped, previous)
				if err != nil {
					t.Fatalf("%s preparation: %v", st.name, err)
				}
				if fast != st.fast {
					t.Fatalf("%s incremental preparation = %v, want %v", st.name, fast, st.fast)
				}
				got, err := merger.MergeListPrices(shipped)
				if err != nil {
					t.Fatalf("%s merge: %v", st.name, err)
				}
				got.Stats.Elapsed = 0
				if tc.wantCost != 0 {
					total := 0.0
					for _, bucket := range got.Buckets {
						if bucket.Counts.Cost != nil {
							total += *bucket.Counts.Cost
						}
					}
					if total != tc.wantCost {
						t.Fatalf("%s view cost = %v, want %v", st.name, total, tc.wantCost)
					}
				}
				gotJSON, err := EncodeHistoryView(HistoryViewSnapshot{Schema: HistoryViewSchema, Merge: got, SourceTime: time.Unix(1, 0)})
				if err != nil {
					t.Fatal(err)
				}
				for run := 0; run < max(tc.fullRuns, 1); run++ {
					full, err := NewHistoryMerger(store).MergeListPrices(shipped)
					if err != nil {
						t.Fatal(err)
					}
					full.Stats.Elapsed = 0
					fullJSON, err := EncodeHistoryView(HistoryViewSnapshot{Schema: HistoryViewSchema, Merge: full, SourceTime: time.Unix(1, 0)})
					if err != nil {
						t.Fatal(err)
					}
					if string(gotJSON) != string(fullJSON) {
						t.Fatalf("%s incremental view differs from full merge %d\n got=%.600s\nfull=%.600s", st.name, run, gotJSON, fullJSON)
					}
				}
				// A merge whose duplicates exceed the retained limit keeps no
				// state, so the next step's preparation refuses.
				merger.Commit(got.Stats.Revision)
				previous = got
			}
		})
	}
}
