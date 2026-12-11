package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/dirwatch"
)

// Fleet regression: an overflow must reconcile immediately and resume watching,
// rather than enter minute-scale fallback.
func TestWatchOverflowReconcilesImmediatelyAndResumes(t *testing.T) {
	s, state := newWatchFixture(t, nil)
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.log = func(format string, args ...any) { t.Logf(format, args...) }
	var watches atomic.Pointer[fakeDirectoryWatch]
	firstOpened := make(chan struct{})
	var opened atomic.Int32
	s.open = func([]string) (directoryWatch, error) {
		watch := &fakeDirectoryWatch{changed: make(chan string, 1), errors: make(chan error, 1)}
		watches.Store(watch)
		if opened.Add(1) == 1 {
			close(firstOpened)
		}
		return watch, nil
	}
	secondPass := make(chan struct{}, 1)
	type timerRecord struct {
		delay  time.Duration
		passes int32
	}
	delays := make(chan timerRecord, 4)
	var passes atomic.Int32
	s.acquire = func(context.Context) (board.Snapshot, error) {
		if passes.Add(1) == 2 {
			secondPass <- struct{}{}
		}
		return state, nil
	}
	s.timer = func(delay time.Duration) (<-chan time.Time, func()) {
		delays <- timerRecord{delay, passes.Load()}
		return make(chan time.Time), func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	<-firstOpened
	if got := <-delays; got.delay != watchFloorGap || got.passes != 1 {
		cancel()
		t.Fatalf("initial wait = %s after %d passes", got.delay, got.passes)
	}
	watches.Load().errors <- dirwatch.ErrOverflow
	<-secondPass
	if got := <-delays; got.delay != watchFloorGap || got.passes != 2 {
		cancel()
		t.Fatalf("post-reconciliation floor wait = %s after %d passes, want ordinary cadence", got.delay, got.passes)
	}
	if passes.Load() != 2 || opened.Load() != 2 {
		cancel()
		t.Fatalf("passes = %d, opened = %d; want one immediate pass and one resumed watch", passes.Load(), opened.Load())
	}
	cancel()
	<-done
}
