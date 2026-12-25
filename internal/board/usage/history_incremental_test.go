package usage

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	edge "github.com/avivsinai/agent-message-queue/usage/edge"
)

// historyIdentityCountingStore counts record reads without changing identities.
type historyIdentityCountingStore struct {
	edge.HistoryPersistence
	loads int
}

func (s *historyIdentityCountingStore) VersionRecord(path string) (edge.HistoryRecordVersion, error) {
	return s.HistoryPersistence.(edge.HistoryRecordVersioner).VersionRecord(path)
}

func (s *historyIdentityCountingStore) LoadRecord(path string) (edge.HistoryRecord, bool, error) {
	s.loads++
	return s.HistoryPersistence.LoadRecord(path)
}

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
		// restoreMtime rewrites this record's current mtime back to its
		// pre-change value while leaving the other record changed.
		restoreMtime string
		remove       string
	}
	type spliceCheck struct {
		name    string
		old     []HistoryBucket
		replace SessionRef
		delta   []HistoryBucket
		rows    int
		// wrongDigest supplies a digest for different bytes than old.
		wrongDigest bool
		// want is the expected bucket order when the splice succeeds.
		want []HistoryBucket
	}
	cases := []struct {
		name             string
		settle           bool
		settleAfterMerge bool
		initial          []edge.HistoryRecord
		steps            []step
		// splices exercises observed splice defects independently of a merge.
		splices []spliceCheck
		// fullRuns repeats the fresh full merge; every run must match.
		fullRuns int
		// wantCost, when set, is the total cost every step's view must show.
		wantCost float64
	}{
		{
			// Regression for the post-merge board audit: a rewritten record whose
			// size and mtime were restored must not survive an incremental splice.
			name:   "same stamp rewrite",
			settle: true,
			initial: []edge.HistoryRecord{
				mergeRecord("/work/target.jsonl", "claude", "target", "claude-sonnet-4-6", 1, at, 20),
				mergeRecord("/work/other.jsonl", "claude", "other", "claude-sonnet-4-6", 2, at, 30),
			},
			steps: []step{{name: "target rewrites with restored stamps", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
				target, other := records["/work/target.jsonl"], records["/work/other.jsonl"]
				target.Rows[0].Counts[0] = 21
				other.Rows[0].Counts[0] = 31
				save(*target, *other)
			}, restoreMtime: "/work/target.jsonl"}},
		},
		{
			// Review finding (NO-GO blocker 5): an identity captured inside the
			// settle window must be read once more after the record settles.
			name:             "unsettled identity is read once more",
			settleAfterMerge: true,
			initial: []edge.HistoryRecord{
				mergeRecord("/work/fresh.jsonl", "claude", "fresh", "claude-sonnet-4-6", 1, at, 20),
				mergeRecord("/work/changed.jsonl", "claude", "changed", "claude-sonnet-4-6", 2, at, 30),
			},
			steps: []step{{name: "unchanged fresh record and changed record", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
				changed := records["/work/changed.jsonl"]
				changed.Rows = append(changed.Rows, row(99, at+1, 2, 1))
				save(*changed)
			}}},
		},
		{
			// Post-merge board audit: deleting a compact record without changing
			// its index entry must not leave the deleted session in a splice.
			name: "deleted record after commit",
			initial: func() []edge.HistoryRecord {
				gone := mergeRecord("/work/gone.jsonl", "claude", "gone", "claude-sonnet-4-6", 1, at, 20)
				gone.File.Missing = true
				return []edge.HistoryRecord{gone, mergeRecord("/work/live.jsonl", "claude", "live", "claude-sonnet-4-6", 2, at, 30)}
			}(),
			steps: []step{{name: "deleted record and changed live record", fast: false, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
				live := records["/work/live.jsonl"]
				live.Rows[0].Counts[0] = 31
				save(*live)
			}, remove: "/work/gone.jsonl"}},
		},
		{
			// PR #2750 review: the splicer must authenticate the exact source,
			// remove every old bucket for a replaced session, and preserve the
			// full write's refusal to publish responses without buckets.
			name: "splice source and tail contracts",
			initial: []edge.HistoryRecord{
				mergeRecord("/work/x.jsonl", "claude", "x", "claude-sonnet-4-6", 1, at, 20),
				mergeRecord("/work/a.jsonl", "claude", "a", "claude-sonnet-4-6", 2, at+1, 30),
			},
			steps: []step{{name: "changed x", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
				x := records["/work/x.jsonl"]
				x.Rows[0].Counts[0] = 21
				save(*x)
			}}},
			splices: func() []spliceCheck {
				x := HistoryBucket{Time: time.Unix(0, at).UTC().Truncate(time.Hour), Harness: "claude", Session: "x", Model: "claude-sonnet-4-6", Counts: Counts{In: 20, Out: 1}}
				xOld := x
				xOld.Time = xOld.Time.Add(time.Hour)
				xDelta := x
				xDelta.Time = xDelta.Time.Add(-time.Hour)
				xDelta.Counts.In = 21
				a := x
				a.Session = "a"
				a.Counts.In = 30
				return []spliceCheck{
					{name: "source digest mismatch", old: []HistoryBucket{x}, replace: SessionRef{Harness: "claude", ID: "x"}, delta: []HistoryBucket{xDelta}, rows: 1, wrongDigest: true},
					{name: "replaced session removes its later buckets", old: []HistoryBucket{a, xOld}, replace: SessionRef{Harness: "claude", ID: "x"}, delta: []HistoryBucket{xDelta}, rows: 2, want: []HistoryBucket{xDelta, a}},
					{name: "responses without output buckets", old: []HistoryBucket{x}, replace: SessionRef{Harness: "claude", ID: "x"}, rows: 5},
				}
			}(),
		},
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
			// Measured on a real board (agent-message-queue-z88z): Claude Code
			// writes one response as several lines, so its row moves to the
			// newest line. Each such move cost a full merge.
			name: "last row moves to a newer line of its response",
			initial: func() []edge.HistoryRecord {
				a := mergeRecord("/work/a.jsonl", "claude", "s1", "claude-sonnet-4-6", 1, at, 20)
				a.Rows = append(a.Rows, row(7, at+1, 10, 30))
				return []edge.HistoryRecord{a, mergeRecord("/work/b.jsonl", "claude", "s2", "claude-sonnet-4-6", 2, at, 30)}
			}(),
			steps: []step{
				{name: "response grows", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					a := records["/work/a.jsonl"]
					a.Rows[1] = row(7, at+2, 11, 45)
					save(*a)
				}},
				{name: "response grows and a subagent repeats it", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					a := records["/work/a.jsonl"]
					a.Rows[1] = row(7, at+3, 12, 50)
					a.Rows = append(a.Rows, row(8, at+4, 13, 5))
					sub := mergeRecord("/work/s1-sub.jsonl", "claude", "s1", "claude-sonnet-4-6", 7, at+1, 30)
					sub.Rows[0].Line = 1
					save(*a, sub)
				}},
				{name: "an older row leaves the record", fast: false, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					a := records["/work/a.jsonl"]
					a.Rows = []edge.HistoryRow{a.Rows[1], row(8, at+5, 14, 6)}
					save(*a)
				}},
			},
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
			name:   "duplicate of a row added incrementally",
			settle: true,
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
			// An armed repeat's prior holder is selected and retained: a
			// subagent repeating a full-merge or incrementally-added parent
			// row, or a record appending a repeat of its own earlier row,
			// arms without retaining per-row hashes between passes.
			name: "selected holder repeat arms incrementally",
			initial: []edge.HistoryRecord{
				mergeRecord("/work/a.jsonl", "claude", "s1", "claude-sonnet-4-6", 1, at, 20),
				mergeRecord("/work/b.jsonl", "claude", "s2", "claude-sonnet-4-6", 2, at, 30),
			},
			steps: []step{
				{name: "append row 77 to parent", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					a := records["/work/a.jsonl"]
					a.Rows = append(a.Rows, row(77, at+4, 2, 25))
					save(*a)
				}},
				{name: "subagent repeats parent rows 1 and 77", fast: true, change: func(save func(...edge.HistoryRecord), _ map[string]*edge.HistoryRecord) {
					sub := mergeRecord("/work/s1-sub.jsonl", "claude", "s1", "claude-sonnet-4-6", 1, at+5, 20)
					sub.Rows[0].Line = 1
					sub.Rows = append(sub.Rows, row(77, at+6, 2, 25))
					save(sub)
				}},
				{name: "record appends repeat of its own row 2", fast: true, change: func(save func(...edge.HistoryRecord), records map[string]*edge.HistoryRecord) {
					b := records["/work/b.jsonl"]
					b.Rows = append(b.Rows, row(2, at+7, 2, 30))
					save(*b)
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
			for _, check := range tc.splices {
				t.Run(check.name, func(t *testing.T) {
					oldView := HistoryViewSnapshot{Schema: HistoryViewSchema, SourceTime: time.Unix(1, 0), Merge: HistoryMerge{Buckets: check.old}}
					oldJSON, err := EncodeHistoryView(oldView)
					if err != nil {
						t.Fatal(err)
					}
					digest := sha256.Sum256(oldJSON)
					if check.wrongDigest {
						digest[0] ^= 1
					}
					head := HistoryViewSnapshot{Schema: HistoryViewSchema, SourceTime: time.Unix(1, 0), Merge: HistoryMerge{Stats: HistoryMergeStats{Rows: check.rows}}}
					var out bytes.Buffer
					err = SpliceHistoryView(&out, bytes.NewReader(oldJSON), head, HistoryMergeDelta{Replaced: map[SessionRef]struct{}{check.replace: {}}, Buckets: check.delta, PreviousRawHash: digest})
					if check.want == nil {
						if err == nil {
							t.Fatalf("invalid splice published %.300s", out.Bytes())
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					var got HistoryViewSnapshot
					if err := json.Unmarshal(out.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
					if len(got.Merge.Buckets) != len(check.want) {
						t.Fatalf("spliced buckets = %+v, want %+v", got.Merge.Buckets, check.want)
					}
					for i := range check.want {
						if got.Merge.Buckets[i].Session != check.want[i].Session || !got.Merge.Buckets[i].Time.Equal(check.want[i].Time) || got.Merge.Buckets[i].Counts.In != check.want[i].Counts.In {
							t.Fatalf("spliced bucket %d = %+v, want %+v", i, got.Merge.Buckets[i], check.want[i])
						}
					}
				})
			}
			storeDir := filepath.Join(t.TempDir(), "usage")
			root, err := usagecache.New(storeDir)
			if err != nil {
				t.Fatal(err)
			}
			store, err := root.History()
			if err != nil {
				t.Fatal(err)
			}
			streamStore := store.(interface {
				edge.HistoryPersistence
				SaveHistoryView([]byte) error
				SaveHistoryViewStream(func(io.Writer) error) ([32]byte, error)
				LoadHistoryView() ([]byte, bool, error)
				HashHistoryView() ([32]byte, bool, error)
			})
			files := map[string]edge.HistoryFile{}
			records := map[string]*edge.HistoryRecord{}
			revision := uint64(0)
			save := func(changed ...edge.HistoryRecord) {
				t.Helper()
				for _, record := range changed {
					// Collector ordering saves the compact record before the index
					// metadata; the record body omits RecordSize and RecordMtimeNS.
					record.Schema = 1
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
					kept := record
					records[record.Path] = &kept
				}
				revision++
				if err := store.SaveIndex(edge.HistoryIndex{Revision: revision, Files: files}); err != nil {
					t.Fatal(err)
				}
			}
			save(tc.initial...)
			if tc.settle {
				time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
			}
			var countStore *historyIdentityCountingStore
			historyStore := edge.HistoryPersistence(store)
			if tc.settleAfterMerge {
				countStore = &historyIdentityCountingStore{HistoryPersistence: store}
				historyStore = countStore
			}
			merger := NewHistoryMerger(historyStore)
			previous, err := merger.MergeListPrices(shipped)
			if err != nil {
				t.Fatal(err)
			}
			merger.Commit(previous.Stats.Revision)
			previousJSON, err := EncodeHistoryView(HistoryViewSnapshot{Schema: HistoryViewSchema, Merge: previous, SourceTime: time.Unix(1, 0)})
			if err != nil {
				t.Fatal(err)
			}
			if err := streamStore.SaveHistoryView(previousJSON); err != nil {
				t.Fatal(err)
			}
			if tc.settleAfterMerge {
				time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
			}
			for _, st := range tc.steps {
				oldFiles := make(map[string]edge.HistoryFile, len(files))
				for path, file := range files {
					oldFiles[path] = file
				}
				st.change(save, records)
				if st.remove != "" {
					name := filepath.Join(storeDir, "history-v1", fmt.Sprintf("%x.json", sha256.Sum256([]byte(st.remove))))
					if err := os.Remove(name); err != nil {
						t.Fatal(err)
					}
				}
				if st.restoreMtime != "" {
					old := oldFiles[st.restoreMtime]
					name := filepath.Join(storeDir, "history-v1", fmt.Sprintf("%x.json", sha256.Sum256([]byte(st.restoreMtime))))
					if err := os.Chtimes(name, time.Unix(0, old.RecordMtimeNS), time.Unix(0, old.RecordMtimeNS)); err != nil {
						t.Fatal(err)
					}
					files[st.restoreMtime] = old
					if err := store.SaveIndex(edge.HistoryIndex{Revision: revision, Files: files}); err != nil {
						t.Fatal(err)
					}
				}
				if tc.settle {
					time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
				}
				if countStore != nil {
					countStore.loads = 0
				}
				fast, err := merger.PrepareIncrementalListPrices(shipped, previous.Stats.Revision)
				if countStore != nil && countStore.loads != 2 {
					t.Fatalf("%s preparation loads = %d, want unchanged settled and changed records", st.name, countStore.loads)
				}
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
				splicedFast := fast && got.Delta != nil
				if splicedFast {
					if got.Buckets != nil {
						t.Fatalf("%s delta merge returned full buckets", st.name)
					}
					delta := *got.Delta
					delta.PreviousRawHash = sha256.Sum256(previousJSON)
					head := got
					head.Delta = nil
					hash, err := streamStore.SaveHistoryViewStream(func(w io.Writer) error {
						return SpliceHistoryView(w, bytes.NewReader(previousJSON), HistoryViewSnapshot{Schema: HistoryViewSchema, Merge: head, SourceTime: time.Unix(1, 0)}, delta)
					})
					if err != nil {
						t.Fatalf("%s splice: %v", st.name, err)
					}
					previousJSON, _, err = streamStore.LoadHistoryView()
					if err != nil || hash != sha256.Sum256(previousJSON) {
						t.Fatalf("%s splice hash: %v", st.name, err)
					}
					var splicedView HistoryViewSnapshot
					if err := json.Unmarshal(previousJSON, &splicedView); err != nil {
						t.Fatal(err)
					}
					got.Buckets = splicedView.Merge.Buckets
				} else if got.Delta != nil {
					t.Fatalf("%s full fallback returned a delta", st.name)
				}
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
					if splicedFast {
						splicedHash, found, err := streamStore.HashHistoryView()
						if err != nil || !found {
							t.Fatalf("%s read spliced hash: found=%t %v", st.name, found, err)
						}
						fullHash, err := streamStore.SaveHistoryViewStream(func(w io.Writer) error {
							return WriteHistoryView(w, HistoryViewSnapshot{Schema: HistoryViewSchema, Merge: full, SourceTime: time.Unix(1, 0)})
						})
						if err != nil {
							t.Fatal(err)
						}
						if splicedHash != fullHash {
							t.Fatalf("%s spliced view differs from fresh full write", st.name)
						}
						previousJSON, _, err = streamStore.LoadHistoryView()
						if err != nil {
							t.Fatal(err)
						}
					} else {
						if _, err := streamStore.SaveHistoryViewStream(func(w io.Writer) error {
							return WriteHistoryView(w, HistoryViewSnapshot{Schema: HistoryViewSchema, Merge: full, SourceTime: time.Unix(1, 0)})
						}); err != nil {
							t.Fatal(err)
						}
						previousJSON = fullJSON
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

// A false repeat among the new rows of one pass costs a full merge. A profiled
// watch at the filter's size limit had 3 among 167 rows
// (agent-message-queue-2677.6). The filter must also keep that rate at four
// times those rows (agent-message-queue-z88z).
func TestHistoryRetainedFilterRarelyReportsFalseRepeats(t *testing.T) {
	const fresh = 20_000
	for _, rows := range []uint64{1_700_000, 7_000_000} {
		seen := newHistoryBloom(historyRetainedBloomBits(int(rows)), historyRetainedBloomProbes)
		for i := range rows {
			seen.add(splitmix64(i))
		}
		repeats := 0
		for i := range uint64(fresh) {
			if !seen.has(splitmix64(i)) {
				t.Fatalf("filter for %d rows lost row %d", rows, i)
			}
			if seen.has(splitmix64(rows + i)) {
				repeats++
			}
		}
		if repeats > 10 {
			t.Errorf("filter for %d rows: false repeats = %d of %d new rows, want at most 10", rows, repeats, fresh)
		}
	}
}
