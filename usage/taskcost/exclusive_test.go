package taskcost

import (
	"strconv"
	"testing"
	"time"
)

func TestExclusiveIntervals(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	hour := time.Hour
	event := func(id string, at time.Time, delivered bool) TaskEvent {
		return TaskEvent{ID: id, At: at, Delivered: delivered}
	}
	base := []TaskEvent{event("task-a", start, false), event("task-a", start.Add(hour), true)}
	rework := []TaskEvent{
		event("task-a", start.Add(3*hour), true),
		event("task-a", start.Add(2*hour), false),
		event("task-a", start, false),
		event("task-a", start.Add(hour), true),
	}
	tests := []struct {
		name           string
		events         []TaskEvent
		spans          int
		want           []bool
		valid          bool
		start, endOpen bool
	}{
		{name: "one closed interval", events: base, spans: 1, want: []bool{true}, valid: true},
		{name: "rework produces two intervals", events: rework, spans: 2, want: []bool{true, true}, valid: true},
		{name: "completed adjacent task is outside", events: concatEvents(base,
			event("old", start.Add(-2*hour), false), event("old", start, true)), spans: 1, want: []bool{true}, valid: true},
		{name: "next task at end is outside", events: concatEvents(base,
			event("next", start.Add(hour), false)), spans: 1, want: []bool{true}, valid: true},
		{name: "overlap blocks attribution", events: concatEvents(base,
			event("task-b", start.Add(30*time.Minute), false), event("task-b", start.Add(2*hour), true)), spans: 1, want: []bool{false}, valid: true},
		{name: "unfinished other task blocks attribution", events: concatEvents(base,
			event("task-b", start.Add(30*time.Minute), false)), spans: 1, want: []bool{false}, valid: true},
		{name: "work during the review gap is exclusive", events: concatEvents(rework,
			event("task-b", start.Add(90*time.Minute), false), event("task-b", start.Add(100*time.Minute), true)), spans: 2, want: []bool{true, true}, valid: true},
		{name: "only the overlapping round is excluded", events: concatEvents(rework,
			event("task-b", start.Add(150*time.Minute), false), event("task-b", start.Add(4*hour), true)), spans: 2, want: []bool{true, false}, valid: true},
		{name: "delivery without a known assignment is scoped to its task", events: concatEvents(base,
			event("unknown-task", start.Add(-hour), true)), spans: 1, want: []bool{true}, valid: true},
		{name: "open rework retains closed rounds and marks the end unknown", events: concatEvents(base,
			event("task-a", start.Add(2*hour), false)), spans: 1, want: []bool{true}, valid: true, endOpen: true},
		{name: "move close precedes same-time reopen", events: []TaskEvent{
			event("task-a", start, false),
			event("task-a", start.Add(hour), false),
			{ID: "task-a", At: start.Add(hour), Closed: true},
			event("task-a", start.Add(2*hour), true),
		}, spans: 2, want: []bool{true, true}, valid: true},
		{name: "missing assignment is start unknown", events: []TaskEvent{event("task-a", start.Add(hour), true)}, start: true},
		{name: "empty history is start unknown", start: true, valid: true},
		{name: "empty task identity fails closed", events: concatEvents(base,
			event("", start.Add(30*time.Minute), false)), spans: 1, want: []bool{true}},
		{name: "zero event time is scoped to its task", events: concatEvents(base,
			event("finished", time.Time{}, false), event("finished", start.Add(-hour), true)), spans: 1, want: []bool{true}, valid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExclusiveIntervals(tt.events, "task-a")
			if got.Valid != tt.valid || got.StartUnknown != tt.start || got.EndUnknown != tt.endOpen || len(got.Spans) != tt.spans {
				t.Fatalf("ExclusiveIntervals = %+v, want spans=%d valid=%v startUnknown=%v endUnknown=%v", got, tt.spans, tt.valid, tt.start, tt.endOpen)
			}
			if len(got.Exclusive) != len(tt.want) {
				t.Fatalf("exclusive = %v, want %v", got.Exclusive, tt.want)
			}
			for i := range tt.want {
				if got.Exclusive[i] != tt.want[i] {
					t.Fatalf("exclusive = %v, want %v", got.Exclusive, tt.want)
				}
			}
		})
	}
}

func TestExclusiveIntervalsByTaskScopesInvalidRecords(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	got := ExclusiveIntervalsByTask([]TaskEvent{
		{ID: "task-a", At: start},
		{ID: "task-a", At: start.Add(time.Hour), Delivered: true},
		{ID: "task-a", At: start.Add(2 * time.Hour), Delivered: true},
		{ID: "unknown", At: start.Add(3 * time.Hour), Delivered: true},
		{ID: "bad-time"},
		{ID: "task-b", At: start.Add(4 * time.Hour)},
		{ID: "task-b", At: start.Add(5 * time.Hour), Delivered: true},
	})
	if got["task-a"].Valid || len(got["task-a"].Spans) != 1 || !got["task-a"].Exclusive[0] {
		t.Fatalf("repeated delivery erased a known interval: %+v", got["task-a"])
	}
	if !got["task-b"].Valid || len(got["task-b"].Spans) != 1 || !got["task-b"].Exclusive[0] {
		t.Fatalf("another task's invalid records poisoned task-b: %+v", got["task-b"])
	}
	if got["unknown"].Valid || !got["unknown"].StartUnknown {
		t.Fatalf("unknown assignment did not fail closed: %+v", got["unknown"])
	}
	if got["bad-time"].Valid {
		t.Fatalf("zero-time record was accepted: %+v", got["bad-time"])
	}
}

func TestExclusiveIntervalsByTaskAllocationScalesWithEvents(t *testing.T) {
	events := make([]TaskEvent, 0, 20000)
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 10000; i++ {
		id := strconv.Itoa(i)
		at := start.Add(time.Duration(i*2) * time.Second)
		events = append(events, TaskEvent{ID: id, At: at}, TaskEvent{ID: id, At: at.Add(time.Second), Delivered: true})
	}
	small := testing.AllocsPerRun(3, func() { ExclusiveIntervalsByTask(events[:2000]) })
	large := testing.AllocsPerRun(3, func() { ExclusiveIntervalsByTask(events) })
	if large > small*40 {
		t.Fatalf("allocations grew faster than the event count: 1k tasks=%v 10k tasks=%v", small, large)
	}
}

func TestExclusiveIntervalsKeepsFirstOpen(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	got := ExclusiveIntervals([]TaskEvent{
		{ID: "task-a", At: start},
		{ID: "task-a", At: start.Add(30 * time.Minute)},
		{ID: "task-a", At: start.Add(time.Hour), Delivered: true},
	}, "task-a")
	if !got.Valid || len(got.Spans) != 1 || !got.Spans[0].Start.Equal(start) || !got.Spans[0].End.Equal(start.Add(time.Hour)) {
		t.Fatalf("later opener moved the interval start: %+v", got)
	}
}

func TestExclusiveIntervalsDoesNotReorderInput(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	events := []TaskEvent{
		{ID: "task-a", At: start.Add(time.Hour), Delivered: true},
		{ID: "task-a", At: start},
	}
	got := ExclusiveIntervals(events, "task-a")
	if !got.Valid || len(got.Exclusive) != 1 || !got.Exclusive[0] {
		t.Fatalf("two valid task events are not exclusive: %+v", got)
	}
	if !events[0].Delivered || events[1].Delivered {
		t.Fatal("ExclusiveIntervals changed the caller's event order")
	}
}

func concatEvents(base []TaskEvent, additional ...TaskEvent) []TaskEvent {
	return append(append([]TaskEvent(nil), base...), additional...)
}
