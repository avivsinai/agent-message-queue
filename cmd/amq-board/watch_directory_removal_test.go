package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Regression for a closed dialog removing its watched directory: removal
// requests reconciliation, not a failed-watch fallback or degraded source.
func TestWatchDirectoryRemovalReconcilesWithoutFallback(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	mailbox := filepath.Join(state.BaseRoot, "agents", "worker")
	for _, dir := range []string{"inbox/new", "inbox/cur", "outbox/sent", "receipts", ".wake.dialog"} {
		if err := os.MkdirAll(filepath.Join(mailbox, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ:    &board.AMQContext{BaseRoot: state.BaseRoot, Sessions: []board.SessionInfo{{Path: state.BaseRoot}}},
		Roster: []board.RosterEntry{{Handle: "worker", ValidHandle: true}},
	}}}
	s.run.held = state
	now := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	var current atomic.Pointer[fakeDirectoryWatch]
	s.open = func([]string) (directoryWatch, error) {
		watch := &fakeDirectoryWatch{changed: make(chan string, 1), errors: make(chan error, 1)}
		current.Store(watch)
		return watch, nil
	}
	if err := s.rebuild(state); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(s.watchPaths, filepath.Join(mailbox, ".wake.dialog")) {
		t.Fatalf("dialog directory is not watched: %v", s.watchPaths)
	}
	if err := os.Remove(filepath.Join(mailbox, ".wake.dialog")); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	s.log = func(format string, args ...any) { _, _ = fmt.Fprintf(&log, format, args...) }
	var passes atomic.Int32
	secondPass := make(chan struct{})
	s.acquire = func(context.Context) (board.Snapshot, error) {
		if passes.Add(1) == 2 {
			close(secondPass)
		}
		return state, nil
	}
	delays := make(chan time.Duration, 4)
	s.timer = func(delay time.Duration) (<-chan time.Time, func()) {
		delays <- delay
		return make(chan time.Time), func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	<-delays
	current.Load().errors <- fmt.Errorf("watch lost for %q: %w", filepath.Join(mailbox, ".wake.dialog"), fs.ErrNotExist)
	select {
	case <-secondPass:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("directory removal did not request a pass")
	}
	cancel()
	<-done
	if len(s.fallbacks) != 0 {
		t.Fatalf("directory removal recorded failures: %+v", s.fallbacks)
	}
	if got := s.run.withWatcherHealth(nil); len(got) != 0 {
		t.Fatalf("directory removal degraded a source: %+v", got)
	}
	if slices.Contains(s.watchPaths, filepath.Join(mailbox, ".wake.dialog")) {
		t.Fatalf("removed directory remains watched: %v", s.watchPaths)
	}
	if strings.Contains(log.String(), "directory watch unavailable") {
		t.Fatalf("directory removal logged a real failure: %q", log.String())
	}
}

func TestWatchHealthClearsAfterOneCleanHourAndSuccessfulRebuild(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	run, _ := watchFixture(t)
	now := time.Date(2026, 12, 16, 19, 0, 0, 0, time.UTC)
	s := &eventScheduler{run: run, now: func() time.Time { return now },
		log: func(format string, args ...any) { _, _ = fmt.Fprintf(&log, format, args...) }}
	for range 3 {
		s.recordFallback(now, "directory watch failed")
	}
	if got := run.withWatcherHealth(nil); len(got) != 1 {
		t.Fatalf("fallback did not degrade the source: %+v", got)
	}
	now = now.Add(time.Hour)
	s.rebuilt(now)
	if got := run.withWatcherHealth(nil); len(got) != 0 {
		t.Fatalf("clean rebuild retained degradation: %+v", got)
	}
	if !s.nextPass.Equal(now) {
		t.Fatalf("health removal did not request publication: %v", s.nextPass)
	}
	if got := strings.Count(log.String(), "amq-board: directory watch works again\n"); got != 1 {
		t.Fatalf("recovery log count = %d: %q", got, log.String())
	}
	s.rebuilt(now)
	if got := strings.Count(log.String(), "amq-board: directory watch works again\n"); got != 1 {
		t.Fatalf("recovery was logged more than once: %q", log.String())
	}
}
