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
// conflicting event history for this task. Reviews and audit records are not
// TaskEvents and cannot open an interval here; callers normalize only
// assignment, fix-verdict, and delivery records into this input.
type IntervalResult struct {
	Spans        []Span
	Exclusive    []bool
	StartUnknown bool
	EndUnknown   bool
	Valid        bool
}

type taskIntervalRef struct {
	taskID string
	index  int
	span   Span
}

type intervalEndpoint struct {
	at    time.Time
	delta int
}

// exclusiveIntervals derives one task from the same per-seat index as
// ExclusiveIntervalsByTask. Input order does not matter and the input slice is
// not mutated.
func exclusiveIntervals(seatTasks []TaskEvent, taskID string) IntervalResult {
	if taskID == "" {
		return IntervalResult{StartUnknown: true}
	}
	result, found := ExclusiveIntervalsByTask(seatTasks)[taskID]
	if !found {
		return IntervalResult{Valid: true, StartUnknown: true}
	}
	return result
}

// ExclusiveIntervalsByTask derives every task's working intervals with one
// event sort and one overlap sweep per seat. A bad record invalidates only its
// task. Open work remains overlapping until a close proves it ended; a later
// assignment never proves that earlier work was abandoned.
func ExclusiveIntervalsByTask(seatTasks []TaskEvent) map[string]IntervalResult {
	results := map[string]IntervalResult{}
	globalValid := true
	ordered := make([]TaskEvent, 0, len(seatTasks))
	for _, event := range seatTasks {
		if event.ID == "" {
			// An unnamed record cannot be assigned to one task. Keep the old
			// fail-closed behavior for the seat rather than guessing its owner.
			globalValid = false
			continue
		}
		result := results[event.ID]
		result.Valid = true
		if event.At.IsZero() {
			result.Valid = false
		} else {
			ordered = append(ordered, event)
		}
		results[event.ID] = result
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
		current, found := open[event.ID]
		if !found || !current.Before(event.At) {
			result := results[event.ID]
			result.Valid = false
			if !assigned[event.ID] {
				result.StartUnknown = true
			}
			results[event.ID] = result
			continue
		}
		intervals[event.ID] = append(intervals[event.ID], Span{Start: current, End: event.At})
		delete(open, event.ID)
	}

	refs := make([]taskIntervalRef, 0, len(ordered)/2)
	for id, spans := range intervals {
		for i, span := range spans {
			refs = append(refs, taskIntervalRef{taskID: id, index: i, span: span})
		}
	}
	for id, start := range open {
		refs = append(refs, taskIntervalRef{taskID: id, index: -1, span: Span{Start: start}})
		result := results[id]
		result.EndUnknown = true
		results[id] = result
	}
	for id, result := range results {
		spans := intervals[id]
		result.Valid = result.Valid && globalValid
		result.Spans = spans
		result.StartUnknown = result.StartUnknown || !assigned[id] && len(spans) == 0
		result.Exclusive = make([]bool, len(spans))
		for i := range result.Exclusive {
			result.Exclusive[i] = true
		}
		results[id] = result
	}

	contested := contestedSpans(refs)
	for _, ref := range refs {
		i := sort.Search(len(contested), func(i int) bool {
			return contested[i].End.IsZero() || ref.span.Start.Before(contested[i].End)
		})
		if i == len(contested) || !SpansOverlap(ref.span, contested[i]) {
			continue
		}
		if ref.index < 0 {
			continue
		}
		result := results[ref.taskID]
		result.Exclusive[ref.index] = false
		results[ref.taskID] = result
	}
	return results
}

// contestedSpans returns the union of timeline segments occupied by at least
// two intervals. One task cannot have two open intervals at once, so an
// intersection with this union proves another task overlapped the candidate.
func contestedSpans(refs []taskIntervalRef) []Span {
	endpoints := make([]intervalEndpoint, 0, len(refs)*2)
	for _, ref := range refs {
		if !ref.span.End.IsZero() && !ref.span.Start.Before(ref.span.End) {
			continue
		}
		endpoints = append(endpoints, intervalEndpoint{at: ref.span.Start, delta: 1})
		if !ref.span.End.IsZero() {
			endpoints = append(endpoints, intervalEndpoint{at: ref.span.End, delta: -1})
		}
	}
	sort.SliceStable(endpoints, func(i, j int) bool { return endpoints[i].at.Before(endpoints[j].at) })
	var contested []Span
	active := 0
	var previous time.Time
	for i := 0; i < len(endpoints); {
		at := endpoints[i].at
		if !previous.IsZero() && active >= 2 {
			contested = append(contested, Span{Start: previous, End: at})
		}
		delta := 0
		for i < len(endpoints) && endpoints[i].at.Equal(at) {
			delta += endpoints[i].delta
			i++
		}
		active += delta
		previous = at
	}
	if !previous.IsZero() && active >= 2 {
		contested = append(contested, Span{Start: previous})
	}
	return contested
}

// OpenInterval reports a task's currently open working span [Start, now)
// and whether the seat was exclusive on that span through now.
type OpenInterval struct {
	Span      Span
	Exclusive bool
	Valid     bool
}

// OpenIntervalsByTask derives the open [start, now) working span for every
// task still open at now on one seat, along with whether the seat was
// exclusive on that span through now. Events after now are ignored so a
// caller's observation clock bounds the sweep.
func OpenIntervalsByTask(seatTasks []TaskEvent, now time.Time) map[string]OpenInterval {
	if now.IsZero() {
		return nil
	}
	bounded := make([]TaskEvent, 0, len(seatTasks))
	globalValid := true
	invalidTask := map[string]bool{}
	for _, event := range seatTasks {
		if event.ID == "" {
			globalValid = false
			continue
		}
		if event.At.IsZero() {
			invalidTask[event.ID] = true
			continue
		}
		if event.At.After(now) {
			continue
		}
		bounded = append(bounded, event)
	}
	sort.SliceStable(bounded, func(i, j int) bool {
		if bounded[i].At.Equal(bounded[j].At) {
			return taskEventCloses(bounded[i]) && !taskEventCloses(bounded[j])
		}
		return bounded[i].At.Before(bounded[j].At)
	})
	open := map[string]time.Time{}
	var refs []taskIntervalRef
	for _, event := range bounded {
		if !taskEventCloses(event) {
			if _, found := open[event.ID]; !found {
				open[event.ID] = event.At
			}
			continue
		}
		start, found := open[event.ID]
		if !found || !start.Before(event.At) {
			invalidTask[event.ID] = true
			continue
		}
		refs = append(refs, taskIntervalRef{taskID: event.ID, span: Span{Start: start, End: event.At}})
		delete(open, event.ID)
	}
	if len(open) == 0 {
		return nil
	}
	openRefs := make([]taskIntervalRef, 0, len(open))
	for id, start := range open {
		if !start.Before(now) {
			continue
		}
		ref := taskIntervalRef{taskID: id, index: -1, span: Span{Start: start, End: now}}
		refs = append(refs, ref)
		openRefs = append(openRefs, ref)
	}
	if len(openRefs) == 0 {
		return nil
	}
	contested := contestedSpans(refs)
	out := make(map[string]OpenInterval, len(openRefs))
	for _, ref := range openRefs {
		i := sort.Search(len(contested), func(i int) bool {
			return contested[i].End.IsZero() || ref.span.Start.Before(contested[i].End)
		})
		overlapped := i < len(contested) && SpansOverlap(ref.span, contested[i])
		valid := globalValid && !invalidTask[ref.taskID]
		out[ref.taskID] = OpenInterval{
			Span:      ref.span,
			Exclusive: valid && !overlapped,
			Valid:     valid,
		}
	}
	return out
}

func taskEventCloses(event TaskEvent) bool {
	return event.Delivered || event.Closed
}

// SpansOverlap reports whether two half-open spans share time. A zero End is
// open; a zero Start is before every time.
func SpansOverlap(a, b Span) bool {
	if !a.End.IsZero() && !b.Start.Before(a.End) {
		return false
	}
	if !b.End.IsZero() && !a.Start.Before(b.End) {
		return false
	}
	return true
}
