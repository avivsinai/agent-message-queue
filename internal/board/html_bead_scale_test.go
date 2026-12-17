package board

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

type beadScaleWriter struct {
	writes int
	bytes  int
}

func (w *beadScaleWriter) Write(p []byte) (int, error) {
	w.writes++
	w.bytes += len(p)
	return len(p), nil
}

func beadScaleModel(n int) Model {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	state := Snapshot{
		Generation: 1, PublishedAt: now,
		Facts: map[string]AliasFact{}, Tasks: map[string]Task{}, Aliases: map[string]string{}, Messages: map[string]Message{},
		Input: Input{Now: now, Config: DefaultConfig(), Known: map[string]string{}},
	}
	items := make([]Item, 0, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("perf-%05d", i)
		ref, _ := Bead(id)
		item := Item{Source: "beads", Namespace: "/repo/.beads", Ref: ref, Title: "Bead " + id,
			State: StateOpenUnowned, Structural: true, UpdatedAt: now, Reason: Reason{Since: now},
			Evidence: []Evidence{{Field: "issue_type", Value: "task", At: now}}}
		alias, _ := nativeAlias("beads", item)
		taskID := "bead:" + id
		state.Facts[alias] = AliasFact{Alias: alias, Fact: item, ObservedAt: now}
		state.Tasks[taskID] = Task{ID: taskID, Title: item.Title, Authority: alias, Aliases: []string{alias}, Fact: item, ObservedAt: now}
		state.Aliases[alias] = taskID
		state.Input.Known[id] = "open"
		items = append(items, item)
	}
	state.Input.Results = []NamedResult{{Name: "beads", Result: Result{Status: StatusOK, Namespace: "/repo/.beads", ObservedAt: now, Items: items, BeadIDs: state.Input.Known}}}
	return state.Project(DefaultConfig(), now, "test")
}

type beadScaleMeasurement struct {
	writes int
	bytes  int
}

func measureBeadHTML(t *testing.T, model Model) beadScaleMeasurement {
	t.Helper()
	out := &beadScaleWriter{}
	if err := WriteHTML(out, model, "amq-board --html"); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	return beadScaleMeasurement{writes: out.writes, bytes: out.bytes}
}

// The full CLI once spent minutes writing a few thousand beads because each
// template fragment became a file write. Keep output and allocations bounded;
// the allocation ratio rejects a quadratic render without CI timing noise.
// The former 5 s wall-clock cap and best-of-3 timing were removed after CI
// run 50058744855 failed the cap with linear growth (1k=454ms, 10k=5.42s for
// 10x beads) and the whole test ran 21.9s. The large model is 4000 beads:
// linear growth gives a ~4.1x allocation ratio there, a quadratic render
// would give ~16x, so the bound still separates the two without CI noise.
// CI run 48945745094 measured 27.2x elapsed with only 8.8x writes.
func TestWriteHTMLBeadScaleStaysBounded(t *testing.T) {
	smallModel := beadScaleModel(1000)
	largeModel := beadScaleModel(4000)
	small := measureBeadHTML(t, smallModel)
	large := measureBeadHTML(t, largeModel)
	t.Logf("1k: writes=%d bytes=%d; 10k: writes=%d bytes=%d",
		small.writes, small.bytes, large.writes, large.bytes)
	if small.writes > 1024 {
		t.Fatalf("1k HTML used %d writes, want at most 1024", small.writes)
	}
	if large.writes > 20*small.writes {
		t.Fatalf("HTML writes grew from %d at 1k to %d at 10k; want less than 20x", small.writes, large.writes)
	}
	smallAlloc := measureAllocBytes(func() {
		if err := WriteHTML(&beadScaleWriter{}, smallModel, "amq-board --html"); err != nil {
			t.Fatalf("WriteHTML 1k: %v", err)
		}
	})
	largeAlloc := measureAllocBytes(func() {
		if err := WriteHTML(&beadScaleWriter{}, largeModel, "amq-board --html"); err != nil {
			t.Fatalf("WriteHTML 10k: %v", err)
		}
	})
	t.Logf("HTML allocations: 1k=%d 10k=%d ratio=%.1f", smallAlloc, largeAlloc, float64(largeAlloc)/float64(smallAlloc))
	if smallAlloc == 0 {
		smallAlloc = 1
	}
	if ratio := float64(largeAlloc) / float64(smallAlloc); ratio >= 20 {
		t.Fatalf("HTML allocation grew %.1fx for 10x beads, want less than 20x", ratio)
	}
}

func TestWriteHTMLReportsBufferedFlushError(t *testing.T) {
	want := errors.New("flush failed")
	if err := WriteHTML(errorWriter{err: want}, Model{}, ""); !errors.Is(err, want) {
		t.Fatalf("WriteHTML error = %v, want %v", err, want)
	}
}

type errorWriter struct{ err error }

func (w errorWriter) Write([]byte) (int, error) { return 0, w.err }
