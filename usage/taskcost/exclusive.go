package taskcost

import (
	"sort"
	"time"
)

// TaskEvent is a normalized work-opening or closing record for one seat
// task. ID is the canonical task identity within one session root. Delivered
// is true only for an explicit context event=delivered record. Closed is a
// dispatch finish/move settlement, which ends work without claiming delivery.
type TaskEvent struct {
	ID        string
	At        time.Time
	Delivered bool
	Closed    bool
}

// Span is one half-open working interval [Start, End). A zero End on an
// internally derived interval means that the work is still open; callers
// never charge an open interval through the current clock.
type Span struct {
	Start, End time.Time
}

// IntervalResult reports the closed intervals for one task and whether the
// seat was exclusive in each. StartUnknown and EndUnknown distinguish missing
// boundaries from overlap with another task. Valid is false for incomplete or
// conflicting event history, including another task's delivery without an
// assignment. Reviews and audit records are not TaskEvents and cannot open an
// interval here; callers normalize only assignment, fix-verdict, and delivery
// records into this input.
type IntervalResult struct {
	Spans        []Span
	Exclusive    []bool
	StartUnknown bool
	EndUnknown   bool
	Valid        bool
}

// ExclusiveIntervals derives working intervals from assignment/fix opening
// events and their next deliveries. It tests exclusivity independently for
// every interval: other work during a review wait does not overlap either
// adjacent round, and one shared round does not invalidate the other rounds.
// Input order does not matter and the input slice is not mutated.
func ExclusiveIntervals(seatTasks []TaskEvent, taskID string) IntervalResult {
	result := IntervalResult{Valid: true}
	if taskID == "" {
		result.StartUnknown, result.Valid = true, false
		return result
	}
	ordered := append([]TaskEvent(nil), seatTasks...)
	for _, event := range ordered {
		if event.ID == "" || event.At.IsZero() {
			result.Valid = false
			return result
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].At.Equal(ordered[j].At) {
			// A move closes the old assignment before opening its successor.
			return taskEventCloses(ordered[i]) && !taskEventCloses(ordered[j])
		}
		return ordered[i].At.Before(ordered[j].At)
	})
	open := map[string]time.Time{}
	intervals := map[string][]Span{}
	assigned := map[string]bool{}
	for _, event := range ordered {
		if !taskEventCloses(event) {
			assigned[event.ID] = true
			if _, found := open[event.ID]; !found {
				open[event.ID] = event.At
			}
			continue
		}
		start, found := open[event.ID]
		if !found || !start.Before(event.At) {
			result.Valid = false
			if event.ID == taskID && !assigned[taskID] {
				result.StartUnknown = true
			}
			return result
		}
		intervals[event.ID] = append(intervals[event.ID], Span{Start: start, End: event.At})
		delete(open, event.ID)
	}
	result.Spans = intervals[taskID]
	_, result.EndUnknown = open[taskID]
	result.StartUnknown = !assigned[taskID] && len(result.Spans) == 0
	for id, start := range open {
		intervals[id] = append(intervals[id], Span{Start: start})
	}
	result.Exclusive = make([]bool, len(result.Spans))
	for i, candidate := range result.Spans {
		result.Exclusive[i] = true
		for id, spans := range intervals {
			if id == taskID {
				continue
			}
			for _, other := range spans {
				if spansOverlap(candidate, other) {
					result.Exclusive[i] = false
					break
				}
			}
			if !result.Exclusive[i] {
				break
			}
		}
	}
	return result
}

func taskEventCloses(event TaskEvent) bool {
	return event.Delivered || event.Closed
}

func spansOverlap(a, b Span) bool {
	if !a.Start.Before(b.Start) && !b.Start.Before(a.Start) {
		return true
	}
	if !b.Start.Before(a.End) {
		return false
	}
	return b.End.IsZero() || a.Start.Before(b.End)
}
