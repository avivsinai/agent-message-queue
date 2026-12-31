package main

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Field defect: on a busy fleet each event moved the end of the wait, so a pass
// waited as long as events came less than one debounce apart.
func TestEventBurstKeepsTheDebounceOfItsFirstEvent(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	var active atomic.Pointer[fakeDirectoryWatch]
	s.open = func([]string) (directoryWatch, error) {
		w := &fakeDirectoryWatch{changed: make(chan string, 4), errors: make(chan error)}
		active.Store(w)
		return w, nil
	}
	var passes atomic.Int32
	s.acquire = func(context.Context) (board.Snapshot, error) {
		passes.Add(1)
		return state, nil
	}
	delays := make(chan time.Duration, 64)
	s.timer = func(delay time.Duration) (<-chan time.Time, func()) {
		delays <- delay
		return make(chan time.Time), func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	if got := <-delays; got != watchFloorGap {
		t.Fatalf("initial wait = %s", got)
	}
	now = now.Add(time.Minute)
	active.Load().changed <- "mailbox/inbox/new"
	if got := <-delays; got != watchDebounce {
		t.Fatalf("first event delay = %s", got)
	}
	now = now.Add(4 * time.Second)
	active.Load().changed <- "mailbox/inbox/new"
	if got := <-delays; got != watchDebounce-4*time.Second {
		t.Fatalf("second event left %s until a pass; want the rest of the first debounce", got)
	}
	now = now.Add(time.Second)
	if !s.timing.ready(now) {
		t.Fatal("the pass is not due one debounce after the first event")
	}
	cancel()
	<-done
}

func TestFirstFloorCheckFollowsTheFirstAcquisition(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	old := state
	old.Generation = 1
	s.run.held = old
	newState := state
	newState.Generation = 2
	first := make(chan int, 1)
	s.floor = &floorNotifier{report: func(_ context.Context, state board.Snapshot, _ error, _, _ bool) (board.NotifyReport, error) {
		select {
		case first <- int(state.Generation):
		default:
		}
		return board.NotifyReport{Evaluated: true}, nil
	}}
	s.acquire = func(context.Context) (board.Snapshot, error) { return newState, nil }
	s.timer = func(time.Duration) (<-chan time.Time, func()) {
		return make(chan time.Time), func() {}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	if got := <-first; got != 2 {
		t.Fatalf("the first floor check read generation %d before acquisition", got)
	}
	<-done
}

// rqu8: the first floor tick after sleep used stale seat and source observations.
func TestPendingAcquisitionSuppressesReadinessOnHeldPreMergeSnapshot(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.run.held = state
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var readiness []bool
	s.floor = &floorNotifier{report: func(_ context.Context, _ board.Snapshot, _ error, _, includeReadiness bool) (board.NotifyReport, error) {
		readiness = append(readiness, includeReadiness)
		if len(readiness) == 3 {
			cancel()
		}
		return board.NotifyReport{Evaluated: true}, nil
	}}
	s.acquire = func(context.Context) (board.Snapshot, error) { return state, nil }
	s.timer = func(time.Duration) (<-chan time.Time, func()) {
		switch len(readiness) {
		case 1:
			// The delivery event queues acquisition after the pre-merge read.
			// The floor is due before that acquisition.
			s.timing = watchTiming{pending: true, debounceUntil: now.Add(watchFloorGap + watchDebounce), lastEventPass: now.Add(watchFloorGap)}
			now = now.Add(watchFloorGap)
		case 2:
			now = now.Add(watchEventGap)
		default:
			return make(chan time.Time), func() {}
		}
		tick := make(chan time.Time, 1)
		tick <- now
		return tick, func() {}
	}
	s.await(ctx)
	if !slices.Equal(readiness, []bool{true, false, true}) {
		t.Fatalf("floor readiness flags = %v, want fresh, pending-suppressed, fresh", readiness)
	}
}

func TestFloorReacquiresAfterGapAndRetriesNextMinute(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	now := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	state.PublishedAt = now
	s.run.held = state
	s.now = func() time.Time { return now }
	acquisitions := 0
	s.acquire = func(context.Context) (board.Snapshot, error) {
		acquisitions++
		return state, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var deferred []bool
	s.floor = &floorNotifier{report: func(_ context.Context, _ board.Snapshot, _ error, afterGap, _ bool) (board.NotifyReport, error) {
		deferred = append(deferred, afterGap)
		return board.NotifyReport{Evaluated: true}, nil
	}}
	s.timer = func(delay time.Duration) (<-chan time.Time, func()) {
		switch len(deferred) {
		case 1:
			now = now.Add(45 * time.Minute)
		case 2:
			if delay != time.Minute {
				t.Fatalf("retry delay = %s", delay)
			}
			now = now.Add(delay)
		default:
			cancel()
			return nil, func() {}
		}
		tick := make(chan time.Time, 1)
		tick <- now
		return tick, func() {}
	}
	s.await(ctx)
	if acquisitions != 3 || !slices.Equal(deferred, []bool{false, true, false}) {
		t.Fatalf("source reads = %d, floor deferrals = %v", acquisitions, deferred)
	}
}

// A laptop that slept woke to a stall notice: the timer started the pass after
// the gap, which holds the stall notices, but the first file a waking seat
// wrote started the next pass after the five-second debounce, before the other
// seats had resumed. A file event after a gap pass now waits the event gap.
func TestFileEventAfterGapPassWaitsTheEventGap(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	state.PublishedAt = now
	s.run.held = state
	s.now = func() time.Time { return now }
	var active atomic.Pointer[fakeDirectoryWatch]
	s.open = func([]string) (directoryWatch, error) {
		w := &fakeDirectoryWatch{changed: make(chan string, 4), errors: make(chan error)}
		active.Store(w)
		return w, nil
	}
	s.acquire = func(context.Context) (board.Snapshot, error) { return state, nil }
	gaps := make(chan bool, 4)
	s.floor = &floorNotifier{report: func(_ context.Context, _ board.Snapshot, _ error, afterGap, _ bool) (board.NotifyReport, error) {
		gaps <- afterGap
		return board.NotifyReport{Evaluated: true}, nil
	}}
	delays := make(chan time.Duration, 8)
	ticks := make(chan time.Time, 1)
	s.timer = func(delay time.Duration) (<-chan time.Time, func()) {
		delays <- delay
		return ticks, func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	<-delays
	now = now.Add(2 * time.Hour)
	ticks <- now
	<-delays
	now = now.Add(time.Second)
	active.Load().changed <- "mailbox/inbox/new"
	if got := <-delays; got != watchEventGap-time.Second {
		t.Fatalf("a file event one second after the gap pass waits %s, want %s", got, watchEventGap-time.Second)
	}
	cancel()
	<-done
	if first, second := <-gaps, <-gaps; first || !second {
		t.Fatalf("floor passes after gap = %v, %v, want false, true", first, second)
	}
}
