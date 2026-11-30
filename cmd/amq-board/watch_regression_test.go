package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestEventBurstSlidesTheDebounce(t *testing.T) {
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
	if got := <-delays; got != watchDebounce {
		t.Fatalf("second event left %s until a pass; want a full debounce", got)
	}
	now = now.Add(time.Second)
	if s.timing.ready(now) {
		t.Fatal("second event's debounce expired after one second")
	}
	cancel()
	<-done
}

func TestFirstFloorCheckFollowsTheFirstAcquisition(t *testing.T) {
	s, state := newWatchFixture(t, nil)
	old := state
	old.Generation = 1
	s.run.held = old
	newState := state
	newState.Generation = 2
	first := make(chan int, 1)
	s.floor = &floorNotifier{report: func(_ context.Context, state board.Snapshot, _ error) (board.NotifyReport, error) {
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
