package main

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func newWatchFixture(t *testing.T, opened *atomic.Int32) (*eventScheduler, board.Snapshot) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "watch-state-test")
	if err != nil {
		t.Fatal(err)
	}
	state := board.Snapshot{BaseRoot: base}
	s := &eventScheduler{
		run:  &syncRun{store: store, held: state},
		root: func() (boardContext, error) { return boardContext{BaseRoot: base, Root: base}, nil },
		open: func([]string) (directoryWatch, error) {
			if opened != nil {
				opened.Add(1)
			}
			return &fakeDirectoryWatch{changed: make(chan string, 4), errors: make(chan error, 4)}, nil
		},
	}
	return s, state
}

func TestFailedSourcePassRetainsTheWatchedRoots(t *testing.T) {
	var opened atomic.Int32
	s, state := newWatchFixture(t, &opened)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	s.acquire = func(context.Context) (board.Snapshot, error) {
		close(started)
		return state, errors.New("source unavailable")
	}
	waiting := make(chan struct{})
	var once sync.Once
	s.timer = func(time.Duration) (<-chan time.Time, func()) {
		once.Do(func() { close(waiting) })
		return nil, func() {}
	}
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	<-started
	// A failed pass projects held state but does not validate new roots.
	// Waiting for the timer proves the pass has settled.
	<-waiting
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("failed-pass watch did not stop")
	}
	if got := opened.Load(); got != 1 {
		t.Fatalf("failed source pass opened %d directory generations, want the original one", got)
	}
}

func TestClosedEventsAreNotAnActiveSelectCase(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "closed-events-test")
	if err != nil {
		t.Fatal(err)
	}
	state := board.Snapshot{BaseRoot: base}
	var active atomic.Pointer[fakeDirectoryWatch]
	var closeCount atomic.Int32
	var spins atomic.Int32
	var passes atomic.Int32
	ready := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &eventScheduler{
		run:  &syncRun{store: store, held: state},
		root: func() (boardContext, error) { return boardContext{BaseRoot: base, Root: base}, nil },
		open: func([]string) (directoryWatch, error) {
			w := &fakeDirectoryWatch{changed: make(chan string), errors: make(chan error)}
			active.Store(w)
			return w, nil
		},
		acquire: func(context.Context) (board.Snapshot, error) {
			passes.Add(1)
			return state, nil
		},
		timer: func(time.Duration) (<-chan time.Time, func()) {
			if spins.Add(1) == 1 {
				close(ready)
			}
			if spins.Load() >= 50 {
				cancel()
			}
			return make(chan time.Time), func() {}
		},
	}
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	<-ready
	active.Load().Close()
	cancel()
	<-done
	if spins.Load() >= 50 {
		t.Fatalf("closed event channel stayed active for %d iterations", spins.Load())
	}
	if passes.Load() != 1 || closeCount.Load() != 0 {
		t.Fatalf("closed channel ran an extra pass: %d", passes.Load())
	}
}
