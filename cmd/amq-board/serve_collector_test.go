package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

type collectorRouteRunner struct {
	board.Runner
	route boardContext
}

func (r collectorRouteRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	if !slices.Equal(argv, []string{"amq", "env", "--json"}) {
		return nil, fmt.Errorf("unexpected command %v", argv)
	}
	return json.Marshal(r.route)
}

func collectorForTest(t *testing.T, run *syncRun, acquire func(context.Context) (board.Snapshot, error)) *serveCollector {
	t.Helper()
	route := boardContext{Root: run.held.BaseRoot, RootID: run.held.BaseRootID, BaseRoot: run.held.BaseRoot, BaseRootID: run.held.BaseRootID}
	env := run.env
	env.Run = collectorRouteRunner{Runner: env.Run, route: route}
	return &serveCollector{dir: run.dir, env: env, store: run.store, logf: t.Logf, acquire: acquire}
}

func TestServeCollectorPublishesAndReleasesLock(t *testing.T) {
	run, _ := watchFixture(t)
	started := make(chan struct{})
	collector := collectorForTest(t, run, func(ctx context.Context) (board.Snapshot, error) {
		if _, err := os.ReadFile(filepath.Join(run.store.Dir, refreshRequestDir, "refresh.json")); err != nil {
			return board.Snapshot{}, err
		}
		state, err := run.store.CommitState(ctx, board.Acquisition{ProjectID: run.held.ProjectID, Input: run.held.Input})
		if err == nil {
			close(started)
		}
		return state, err
	})
	var logs bytes.Buffer
	collector.logf = func(format string, args ...any) { _, _ = fmt.Fprintf(&logs, format, args...) }
	if err := requestRefresh(&run.store, run.held.Generation, time.Now()); err != nil {
		t.Fatal(err)
	}
	collector.Start(t.Context())
	defer collector.Stop()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("collector did not publish")
	}
	generation, err := run.store.PublishedGeneration(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if generation == run.held.Generation {
		t.Fatalf("generation stayed %d", generation)
	}
	if release, err := startBoardWatchLock(run.store.Dir, &bytes.Buffer{}); !errors.Is(err, errBoardWatcherRunning) {
		if release != nil {
			release()
		}
		t.Fatalf("concurrent lock error = %v", err)
	}
	collector.Stop()
	release, err := startBoardWatchLock(run.store.Dir, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("lock not released on cancellation: %v", err)
	}
	release()
	if text := logs.String(); strings.Contains(text, "amq-board: amq-board:") || strings.Contains(text, "\n\n") {
		t.Fatalf("collector log has a duplicate prefix or blank line: %q", text)
	}
}

func TestServeCollectorDefersToRunningWatch(t *testing.T) {
	run, _ := watchFixture(t)
	wanted, err := startBoardWatchIntentLock(run.store.Dir, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	defer wanted()
	release, err := startBoardWatchLock(run.store.Dir, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var calls atomic.Int32
	collector := collectorForTest(t, run, func(context.Context) (board.Snapshot, error) {
		calls.Add(1)
		return board.Snapshot{}, errors.New("unexpected acquisition")
	})
	collector.collect(t.Context())
	if calls.Load() != 0 || collector.isStopped() {
		t.Fatalf("calls = %d, stopped = %t", calls.Load(), collector.isStopped())
	}
}

func TestServeCollectorYieldsToWatch(t *testing.T) {
	run, _ := watchFixture(t)
	started := make(chan struct{})
	collector := collectorForTest(t, run, func(ctx context.Context) (board.Snapshot, error) {
		close(started)
		<-ctx.Done()
		return board.Snapshot{}, ctx.Err()
	})
	collector.Start(t.Context())
	defer collector.Stop()
	waitCollectorSignal(t, started)
	wanted, err := startBoardWatchIntentLock(run.store.Dir, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	defer wanted()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type result struct {
		release func()
		err     error
	}
	acquired := make(chan result, 1)
	go func() {
		release, err := waitBoardWatchLock(ctx, run.store.Dir, &bytes.Buffer{})
		acquired <- result{release, err}
	}()
	select {
	case got := <-acquired:
		if got.err != nil {
			t.Fatal(got.err)
		}
		got.release()
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not take the lock from serve")
	}
	collector.Stop()
	if collector.isStopped() {
		t.Fatal("a wanted watch is reported as a stopped collector")
	}
}

func TestServeCollectorLogsFirstFailureOnce(t *testing.T) {
	run, _ := watchFixture(t)
	collector := collectorForTest(t, run, nil)
	collector.env.Run = failingTokenRunner{err: fs.ErrPermission}
	var logs bytes.Buffer
	collector.logf = func(format string, args ...any) { _, _ = fmt.Fprintf(&logs, format, args...) }
	collector.collect(t.Context())
	collector.collect(t.Context())
	const want = "amq-board: board collector unavailable: permission denied\n"
	if logs.String() != want {
		t.Fatalf("failure log = %q, want one line %q", logs.String(), want)
	}
}

func TestServeCollectorRestartsAfterRefresh(t *testing.T) {
	run, _ := watchFixture(t)
	started := make(chan struct{}, 2)
	collector := collectorForTest(t, run, func(ctx context.Context) (board.Snapshot, error) {
		started <- struct{}{}
		<-ctx.Done()
		return board.Snapshot{}, ctx.Err()
	})
	collector.Start(t.Context())
	waitCollectorSignal(t, started)
	collector.Stop()
	restartServeCollector(t.Context(), collector, serveResumedOld)
	defer collector.Stop()
	waitCollectorSignal(t, started)
}

func TestServeCollectorHealthFollowsState(t *testing.T) {
	store, initial := retroServeStore(t)
	var collector serveCollector
	cfg := board.DefaultFileConfig()
	cache := newServeSnapshot(&store, t.TempDir(), "", &collector)
	cache.retro = retroSchedulerForFixture(store)
	cache.history = nil
	build := serveBuilder(cache, time.Now, t.Logf, func() {})
	model := build(t.Context(), cfg)
	if hasStoppedCollectorSource(model) {
		t.Fatal("starting collector shows a failure")
	}
	if !cache.ready(t.Context(), cfg.Board, initial.Generation, cache.bucket) {
		t.Fatal("unchanged collector state was not ready")
	}
	collector.state.Store(collectorStopped)
	if cache.ready(t.Context(), cfg.Board, initial.Generation, cache.bucket) {
		t.Fatal("stopped collector kept the old page ready")
	}
	model = build(t.Context(), cfg)
	if !hasStoppedCollectorSource(model) {
		t.Fatalf("stopped collector source missing: %+v", model.Sources)
	}
	var page strings.Builder
	if err := board.WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Data collection", collectorStoppedDetail} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("Health lacks %q", want)
		}
	}
	pane, err := board.PaneJSON(model)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(pane, []byte(collectorStoppedDetail)) {
		t.Fatalf("pane lacks collector reason: %s", pane)
	}
	collector.state.Store(collectorRunning)
	if cache.ready(t.Context(), cfg.Board, initial.Generation, cache.bucket) {
		t.Fatal("collector recovery kept the old page ready")
	}
	if model = build(t.Context(), cfg); hasStoppedCollectorSource(model) {
		t.Fatal("collector recovery kept the failure source")
	}
}

func hasStoppedCollectorSource(model board.Model) bool {
	return slices.ContainsFunc(model.Sources, func(source board.SourceView) bool {
		return source.Name == "board-collector" && source.Status == board.StatusDegraded && source.Detail == collectorStoppedDetail
	})
}

func waitCollectorSignal(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("collector did not start acquisition")
	}
}
