package taskcost

import (
	"sort"
	"time"
)

// TaskEvent is a normalized assignment or delivery for one seat task. ID is
// the canonical task label or context task, and At is the message creation
// time. Delivered is true only for a context event=delivered record. Inputs
// cover the complete task history needed to establish exclusivity, including
// earlier open tasks and all rework rounds.
type TaskEvent struct {
	ID        string
	At        time.Time
	Delivered bool
}

// Exclusive reports whether exactly one open task occupies [start, end).
// Start and end must be that task's first assignment and last delivered
// event, so an earlier round's delivery cannot truncate the charged span.
// Input order does not matter. Incomplete or invalid histories fail closed.
func Exclusive(seatTasks []TaskEvent, start, end time.Time) bool {
	if !start.Before(end) {
		return false
	}
	ordered := append([]TaskEvent(nil), seatTasks...)
	for _, event := range ordered {
		if event.ID == "" || event.At.IsZero() {
			return false
		}
	}
	// Do not mutate the input slice. An assignment sorts before a delivery
	// at the same instant, so task identity is derived before its completion.
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].At.Equal(ordered[j].At) {
			return !ordered[i].Delivered && ordered[j].Delivered
		}
		return ordered[i].At.Before(ordered[j].At)
	})
	type interval struct{ start, end time.Time } // Zero end means still open.
	type task struct {
		first, openStart, lastDelivered time.Time
		assigned, open                  bool
		intervals                       []interval
	}
	tasks := make(map[string]*task)
	for _, event := range ordered {
		current := tasks[event.ID]
		if current == nil {
			current = &task{}
			tasks[event.ID] = current
		}
		if !event.Delivered {
			if !current.assigned {
				current.first, current.assigned = event.At, true
			}
			if !current.open {
				current.openStart, current.open = event.At, true
			}
			continue
		}
		if !current.open {
			return false // Delivery without its assignment is incomplete history.
		}
		current.intervals = append(current.intervals, interval{start: current.openStart, end: event.At})
		current.open = false
		if event.At.After(current.lastDelivered) {
			current.lastDelivered = event.At
		}
	}
	open, candidate := 0, 0
	for _, current := range tasks {
		if current.open {
			current.intervals = append(current.intervals, interval{start: current.openStart})
		}
		if !current.open && current.first.Equal(start) && current.lastDelivered.Equal(end) {
			candidate++
		}
		for _, interval := range current.intervals {
			if !interval.start.Before(end) {
				continue // Starts at or after this interval's exclusive end.
			}
			if !interval.end.IsZero() && !start.Before(interval.end) {
				continue // Closed before this interval. End itself is outside [start, end).
			}
			open++
			break
		}
	}
	return open == 1 && candidate == 1
}
