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
	writes  int
	bytes   int
	elapsed time.Duration
}

func measureBeadHTML(t *testing.T, model Model) beadScaleMeasurement {
	t.Helper()
	var best beadScaleMeasurement
	for run := 0; run < 3; run++ {
		out := &beadScaleWriter{}
		start := time.Now()
		if err := WriteHTML(out, model, "amq-board --html"); err != nil {
			t.Fatalf("WriteHTML: %v", err)
		}
		elapsed := time.Since(start)
		if run == 0 || elapsed < best.elapsed {
			best = beadScaleMeasurement{writes: out.writes, bytes: out.bytes, elapsed: elapsed}
		}
	}
	return best
}

// The full CLI once spent minutes writing a few thousand beads because each
// template fragment became a file write. Keep output bounded at both sizes;
// the timing ratio also rejects a quadratic render that stays under the time
// limit at 1k beads.
func TestWriteHTMLBeadScaleStaysBounded(t *testing.T) {
	small := measureBeadHTML(t, beadScaleModel(1000))
	large := measureBeadHTML(t, beadScaleModel(10000))
	t.Logf("1k: writes=%d bytes=%d best=%s; 10k: writes=%d bytes=%d best=%s",
		small.writes, small.bytes, small.elapsed, large.writes, large.bytes, large.elapsed)
	if small.writes > 1024 {
		t.Fatalf("1k HTML used %d writes, want at most 1024", small.writes)
	}
	if large.writes > 20*small.writes {
		t.Fatalf("HTML writes grew from %d at 1k to %d at 10k; want less than 20x", small.writes, large.writes)
	}
	if small.elapsed > 5*time.Second || large.elapsed > 5*time.Second {
		t.Fatalf("HTML render exceeded 5s: 1k=%s 10k=%s", small.elapsed, large.elapsed)
	}
	if ratio := float64(large.elapsed) / float64(small.elapsed); ratio >= 20 {
		t.Fatalf("HTML render time grew %.1fx for 10x beads, want less than 20x", ratio)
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
