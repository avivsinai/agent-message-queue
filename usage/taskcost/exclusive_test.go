package taskcost

import (
	"testing"
	"time"
)

func TestExclusive(t *testing.T) {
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
		name   string
		events []TaskEvent
		end    time.Time
		want   bool
	}{
		{name: "one task across the interval", events: base, end: start.Add(hour), want: true},
		{name: "rework counts once through final delivery", events: rework, end: start.Add(3 * hour), want: true},
		{name: "earlier rework delivery cannot close span", events: rework, end: start.Add(hour)},
		{name: "completed adjacent task is outside", events: concatEvents(base,
			event("old", start.Add(-2*hour), false), event("old", start, true)), end: start.Add(hour), want: true},
		{name: "next task at end is outside", events: concatEvents(base,
			event("next", start.Add(hour), false)), end: start.Add(hour), want: true},
		{name: "overlap blocks attribution", events: concatEvents(base,
			event("task-b", start.Add(30*time.Minute), false), event("task-b", start.Add(2*hour), true)), end: start.Add(hour)},
		{name: "unfinished other task blocks attribution", events: concatEvents(base,
			event("task-b", start.Add(30*time.Minute), false)), end: start.Add(hour)},
		{name: "later rework does not erase prior overlap", events: concatEvents(base,
			event("task-b", start.Add(30*time.Minute), false), event("task-b", start.Add(40*time.Minute), true),
			event("task-b", start.Add(2*hour), false), event("task-b", start.Add(3*hour), true)), end: start.Add(hour)},
		{name: "delivery without a known assignment fails closed", events: concatEvents(base,
			event("unknown-task", start.Add(-hour), true)), end: start.Add(hour)},
		{name: "unfinished rework is not final", events: concatEvents(base,
			event("task-a", start.Add(2*hour), false)), end: start.Add(3 * hour)},
		{name: "open rework invalidates earlier delivery", events: concatEvents(base,
			event("task-a", start.Add(2*hour), false)), end: start.Add(hour)},
		{name: "missing assignment fails closed", events: []TaskEvent{event("task-a", start.Add(hour), true)}, end: start.Add(hour)},
		{name: "empty history fails closed", end: start.Add(hour)},
		{name: "empty task identity fails closed", events: concatEvents(base,
			event("", start.Add(30*time.Minute), false)), end: start.Add(hour)},
		{name: "zero event time fails closed", events: concatEvents(base,
			event("finished", time.Time{}, false), event("finished", start.Add(-hour), true)), end: start.Add(hour)},
		{name: "empty interval fails closed", events: base, end: start},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Exclusive(tt.events, start, tt.end); got != tt.want {
				t.Fatalf("Exclusive = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestExclusiveDoesNotReorderInput(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	events := []TaskEvent{
		{ID: "task-a", At: start.Add(time.Hour), Delivered: true},
		{ID: "task-a", At: start},
	}
	if !Exclusive(events, start, start.Add(time.Hour)) {
		t.Fatal("two valid task events are not exclusive")
	}
	if !events[0].Delivered || events[1].Delivered {
		t.Fatal("Exclusive changed the caller's event order")
	}
}

func concatEvents(base []TaskEvent, additional ...TaskEvent) []TaskEvent {
	return append(append([]TaskEvent(nil), base...), additional...)
}
