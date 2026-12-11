package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/dirwatch"
)

// Fleet regression: an overflow after a partial publication must reopen the
// validated set and reconcile immediately, then resume ordinary floor timing.
func TestWatchOverflowReconcilesImmediatelyAndResumes(t *testing.T) {
	s, state := newWatchFixture(t, nil)
	state.BaseRootID = "root-id"
	s.run.held = state
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ: &board.AMQContext{BaseRoot: state.BaseRoot, Sessions: []board.SessionInfo{{Path: state.BaseRoot}}},
	}}}
	s.root = func() (boardContext, error) {
		return boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: "root-id", BaseRootID: "root-id"}, nil
	}
	var watches atomic.Pointer[fakeDirectoryWatch]
	var opened atomic.Int32
	s.open = func([]string) (directoryWatch, error) {
		watch := &fakeDirectoryWatch{changed: make(chan string, 1), errors: make(chan error, 1)}
		watches.Store(watch)
		opened.Add(1)
		return watch, nil
	}
	if err := s.rebuild(state); err != nil {
		t.Fatal(err)
	}
	partial := state
	partial.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{ReadFailed: true, AMQ: &board.AMQContext{}}}}
	if err := s.rebuild(partial); err != nil {
		t.Fatal(err)
	}
	s.run.held = partial
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.log = func(format string, args ...any) { t.Logf(format, args...) }
	firstPass := make(chan struct{})
	secondPass := make(chan struct{})
	var passes atomic.Int32
	s.acquire = func(context.Context) (board.Snapshot, error) {
		if passes.Add(1) == 1 {
			close(firstPass)
		} else {
			close(secondPass)
		}
		return state, nil
	}
	type timerRecord struct {
		delay  time.Duration
		passes int32
	}
	delays := make(chan timerRecord, 4)
	s.timer = func(delay time.Duration) (<-chan time.Time, func()) {
		delays <- timerRecord{delay, passes.Load()}
		return make(chan time.Time), func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	<-firstPass
	if got := <-delays; got.delay != watchFloorGap || got.passes != 1 {
		cancel()
		t.Fatalf("initial wait = %s after %d passes", got.delay, got.passes)
	}
	watches.Load().errors <- fmt.Errorf("native watch: %w", dirwatch.ErrOverflow)
	<-secondPass
	if got := <-delays; got.delay != watchFloorGap || got.passes != 2 {
		cancel()
		t.Fatalf("post-reconciliation wait = %s after %d passes", got.delay, got.passes)
	}
	if opened.Load() != 2 || watches.Load().closed.Load() != 0 {
		cancel()
		t.Fatalf("opened = %d, resumed watch closed = %d", opened.Load(), watches.Load().closed.Load())
	}
	cancel()
	<-done
}
