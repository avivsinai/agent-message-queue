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
	s.open = func([]string) (directoryWatch, error) {
		watch := &fakeDirectoryWatch{changed: make(chan string, 1), errors: make(chan error, 1)}
		watches.Store(watch)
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
	delays := make(chan time.Duration, 1)
	s.timer = func(delay time.Duration) (<-chan time.Time, func()) {
		delays <- delay
		return make(chan time.Time), func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	<-firstPass
	if s.validated == nil {
		t.Fatal("first pass did not retain validation")
	}
	if got := <-delays; got != watchFloorGap {
		cancel()
		t.Fatalf("initial floor wait = %s", got)
	}
	watches.Load().errors <- fmt.Errorf("native watch: %w", dirwatch.ErrOverflow)
	select {
	case <-secondPass:
	case got := <-delays:
		cancel()
		t.Fatalf("overflow selected timer %s after %d acquisition(s)", got, passes.Load())
	}
	if got := <-delays; got != watchFloorGap {
		cancel()
		t.Fatalf("post-reconciliation wait = %s, want ordinary floor", got)
	}
	if passes.Load() != 2 || watches.Load().closed.Load() != 0 {
		cancel()
		t.Fatalf("passes = %d, resumed watch closed = %d", passes.Load(), watches.Load().closed.Load())
	}
	cancel()
	<-done
}
