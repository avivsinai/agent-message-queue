package thread

import (
	"fmt"
	"runtime"
	"testing"
	"time"
)

// Bead agent-message-queue-83n7: classifyLineage allocated a fresh
// map[*record]bool per message and ReduceObligations grew records/order from
// zero capacity with one heap allocation per record.
func TestReduceObligationsBoundsAllocations(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const threads = 80
	const perThread = 25 // 2,000 entries total
	entries := make([]Entry, 0, threads*perThread+2)
	for th := range threads {
		threadID := fmt.Sprintf("work/t-%03d", th)
		var prevID string
		for j := range perThread {
			id := fmt.Sprintf("2026-12-01T%02d-%02d-%02d.000Z_pid1_%04x", th/60, th%60, j, th*perThread+j)
			ts := base.Add(time.Duration(th*perThread+j) * time.Second)
			e := Entry{
				ID: id, Thread: threadID, From: "lead", To: []string{"coder"},
				Kind: "status", Created: ts.Format(time.RFC3339), RawTime: ts,
				Occurrences: []Occurrence{{Session: "s1", Agent: "lead"}},
			}
			if j == 0 {
				e.Kind = "todo"
			} else if j == perThread-1 && th%2 == 0 {
				e.From, e.To = "coder", []string{"lead"}
				e.Labels = []string{"done"}
				e.Refs = []string{prevID}
			} else {
				e.Refs = []string{prevID}
			}
			prevID = id
			entries = append(entries, e)
		}
	}
	// Include a 2-node reference cycle to prove cycle detection matches without a map.
	c1 := Entry{
		ID: "2026-12-01T23-00-01.000Z_pid1_cyc1", Thread: "work/cycle",
		From: "lead", To: []string{"coder"}, Kind: "status",
		Refs:    []string{"2026-12-01T23-00-02.000Z_pid1_cyc2"},
		Created: base.Add(23 * time.Hour).Format(time.RFC3339), RawTime: base.Add(23 * time.Hour),
		Occurrences: []Occurrence{{Session: "s1", Agent: "lead"}},
	}
	c2 := Entry{
		ID: "2026-12-01T23-00-02.000Z_pid1_cyc2", Thread: "work/cycle",
		From: "coder", To: []string{"lead"}, Kind: "status",
		Refs:    []string{c1.ID},
		Created: base.Add(23*time.Hour + time.Second).Format(time.RFC3339), RawTime: base.Add(23*time.Hour + time.Second),
		Occurrences: []Occurrence{{Session: "s1", Agent: "coder"}},
	}
	entries = append(entries, c1, c2)

	red := ReduceObligations(nil, entries, time.Time{}, nil)
	if len(red.Obligations) != threads {
		t.Fatalf("Obligations = %d, want %d", len(red.Obligations), threads)
	}
	if len(red.Unresolved) != 2 || red.Unresolved[0].Reason != "cycle" || red.Unresolved[1].Reason != "cycle" {
		t.Fatalf("Unresolved = %+v, want 2 cycle entries", red.Unresolved)
	}

	// Warm once, then measure average allocation bytes per reduction.
	_ = ReduceObligations(nil, entries, time.Time{}, nil)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	const runs = 3
	for range runs {
		_ = ReduceObligations(nil, entries, time.Time{}, nil)
	}
	runtime.ReadMemStats(&after)
	gotBytes := (after.TotalAlloc - before.TotalAlloc) / runs
	gotAllocs := testing.AllocsPerRun(3, func() {
		_ = ReduceObligations(nil, entries, time.Time{}, nil)
	})
	t.Logf("ReduceObligations(%d entries): %.0f allocs, %d bytes", len(entries), gotAllocs, gotBytes)
	const maxAllocs = 3_000
	if gotAllocs > maxAllocs {
		t.Fatalf("ReduceObligations did %.0f allocs (%d bytes) for %d entries, want <= %d allocs", gotAllocs, gotBytes, len(entries), maxAllocs)
	}
}
