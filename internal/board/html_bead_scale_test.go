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
// template fragment became a file write. Keep output and allocations bounded:
// the writes and allocation ratios, both derived from the model size ratio,
// reject a quadratic render without CI timing noise. There is no wall-clock
// bound: CI run 50058744855 failed a 5 s cap with linear growth (1k=454ms,
// 10k=5.42s).
const smallBeads, largeBeads = 1000, 4000

func TestWriteHTMLBeadScaleStaysBounded(t *testing.T) {
	scale := largeBeads / smallBeads
	smallModel := beadScaleModel(smallBeads)
	largeModel := beadScaleModel(largeBeads)
	small := measureBeadHTML(t, smallModel)
	large := measureBeadHTML(t, largeModel)
	t.Logf("%d beads: writes=%d bytes=%d; %d beads: writes=%d bytes=%d",
		smallBeads, small.writes, small.bytes, largeBeads, large.writes, large.bytes)
	if small.writes > 1024 {
		t.Fatalf("%d-bead HTML used %d writes, want at most 1024", smallBeads, small.writes)
	}
	if large.writes >= 2*scale*small.writes {
		t.Fatalf("HTML writes grew from %d at %d beads to %d at %d beads; want less than %dx",
			small.writes, smallBeads, large.writes, largeBeads, 2*scale)
	}
	smallAlloc := measureAllocBytes(func() {
		if err := WriteHTML(&beadScaleWriter{}, smallModel, "amq-board --html"); err != nil {
			t.Fatalf("WriteHTML %d beads: %v", smallBeads, err)
		}
	})
	largeAlloc := measureAllocBytes(func() {
		if err := WriteHTML(&beadScaleWriter{}, largeModel, "amq-board --html"); err != nil {
			t.Fatalf("WriteHTML %d beads: %v", largeBeads, err)
		}
	})
	t.Logf("HTML allocations: %d=%d %d=%d ratio=%.1f", smallBeads, smallAlloc, largeBeads, largeAlloc, float64(largeAlloc)/float64(smallAlloc))
	if smallAlloc == 0 {
		smallAlloc = 1
	}
	if ratio := float64(largeAlloc) / float64(smallAlloc); ratio >= 2*float64(scale) {
		t.Fatalf("HTML allocation grew %.1fx for %dx beads, want less than %dx", ratio, scale, 2*scale)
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
