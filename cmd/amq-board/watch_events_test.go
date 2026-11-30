package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/dirwatch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestWatchTimingKeepsTheEventWindowAndSlowFloor(t *testing.T) {
	base := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	s := watchTiming{lastEventPass: base}
	s.changed(base.Add(6*time.Second), false)
	if s.ready(base.Add(10*time.Second)) || s.ready(base.Add(16*time.Second)) {
		t.Fatal("event wait ignored either debounce or the event gap")
	}
	if got := s.next(); !got.Equal(base.Add(watchEventGap)) {
		t.Fatalf("burst timing %s", got)
	}
	s.lastEventPass = base.Add(-watchEventGap)
	s.changed(base, false)
	if !s.ready(base.Add(watchDebounce)) || !s.next().Equal(base.Add(watchDebounce)) {
		t.Fatal("a quiet event did not request its debounced pass")
	}
}

func TestWatchDirectoriesFlatTracksAndNewSeats(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	makeMailbox := func(root, handle string) {
		t.Helper()
		for _, dir := range []string{"inbox/new", "inbox/cur", "outbox/sent", "receipts", "wake/dialog"} {
			if err := os.MkdirAll(filepath.Join(root, "agents", handle, dir), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	makeMailbox(base, "lead")
	makeMailbox(base, "quiet-seat")
	if err := os.MkdirAll(filepath.Join(base, "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	makeMailbox(filepath.Join(base, "work"), "worker")
	state := board.Snapshot{BaseRoot: base, Input: board.Input{Results: []board.NamedResult{{
		Name: "amq", Result: board.Result{
			AMQ:    &board.AMQContext{Sessions: []board.SessionInfo{{Name: "work", Path: filepath.Join(base, "work")}}},
			Roster: []board.RosterEntry{{Handle: "lead", ValidHandle: true}, {Session: "work", Handle: "worker", ValidHandle: true}},
		},
	}}}}
	state.Input.Results[0].Result.Roster = append(state.Input.Results[0].Result.Roster, board.RosterEntry{Handle: "quiet-seat", ValidHandle: true})
	dirs, err := WatchDirectories(state, boardContext{BaseRoot: base, Root: base}, "/store")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(base, "agents"), filepath.Join(base, "agents", "lead"), filepath.Join(base, "agents", "lead", "inbox", "cur"), filepath.Join(base, "agents", "quiet-seat", "inbox", "new"), filepath.Join(base, "work", "agents", "worker", "outbox", "sent"), "/store/" + refreshRequestDir} {
		if !slices.Contains(dirs.Paths, path) {
			t.Fatalf("missing watch path %s: %v", path, dirs.Paths)
		}
	}
}

func TestWatchDirectoriesRefusesUnknownAndDetachedMailboxes(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Without an acquired roster, message history must not make a detached
	// path a watched mailbox. This is a rejected invalid roster, not a hidden
	// fallback to the evidence tree.
	state := board.Snapshot{BaseRoot: base, Input: board.Input{Results: []board.NamedResult{{
		Name: "amq", Result: board.Result{AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "external", Path: filepath.Join(base, "..", "external")}}}, Roster: []board.RosterEntry{{Handle: "x", ValidHandle: true}, {Session: "external", Handle: "x", ValidHandle: true}}},
	}}}}
	if _, err := WatchDirectories(state, boardContext{BaseRoot: base, Root: base}, "/store"); err == nil || !strings.Contains(err.Error(), "non-canonical") {
		t.Fatalf("outside root accepted: %v", err)
	}
	state.Input.Results[0].Result.Roster = state.Input.Results[0].Result.Roster[:1]
	state.Input.Results[0].Result.Roster[0].ValidHandle = false
	if _, err := WatchDirectories(state, boardContext{BaseRoot: base, Root: base}, "/store"); err == nil {
		t.Fatal("invalid handle accepted")
	}
}

func TestRequestFileOnlyRequestsAndKeepsSourceProof(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err = requestRefresh(&store, 7, time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	data, err := fsq.ReadRegularNoFollowBounded(filepath.Join(store.Dir, refreshRequestDir, "refresh.json"), 4096)
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		Generation uint64 `json:"generation"`
	}
	if err := json.Unmarshal(data, &request); err != nil || request.Generation != 7 {
		t.Fatalf("request file: %+v %v", request, err)
	}
	if fresh := store.Freshness(); !fresh.At.IsZero() {
		t.Fatalf("a user's refresh request changed the source proof: %+v", fresh)
	}
}

type fakeDirectoryWatch struct {
	changed chan string
	errors  chan error
	closed  atomic.Int32
}

func (f *fakeDirectoryWatch) Events() <-chan string { return f.changed }
func (f *fakeDirectoryWatch) Errors() <-chan error  { return f.errors }
func (f *fakeDirectoryWatch) Close() {
	if f.closed.Add(1) == 1 {
		close(f.changed)
		close(f.errors)
	}
}

func TestEventSchedulerClosesTheWatcherBeforeAReopenAndReopensOnMembership(t *testing.T) {
	state := board.Snapshot{BaseRoot: t.TempDir()}
	root, err := filepath.EvalSymlinks(state.BaseRoot)
	if err != nil {
		t.Fatal(err)
	}
	state.BaseRoot = root
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(root, identity, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	scheduler := &eventScheduler{run: &syncRun{store: store, held: state}, now: time.Now,
		root: func() (boardContext, error) { return boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot}, nil }}
	var watches []*fakeDirectoryWatch
	scheduler.open = func(paths []string) (directoryWatch, error) {
		watch := &fakeDirectoryWatch{changed: make(chan string, 2), errors: make(chan error)}
		watches = append(watches, watch)
		return watch, nil
	}
	if err := scheduler.rebuild(state); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.rebuild(state); err != nil {
		t.Fatal(err)
	}
	watches[1].changed <- filepath.Join(root, "agents", "quiet-seat", "inbox", "new")
	if err := scheduler.rebuild(state); err != nil {
		t.Fatal(err)
	}
	if len(watches) != 3 || watches[0].closed.Load() != 1 {
		t.Fatalf("old directory descriptors not closed before reopen: %+v", watches)
	}
	if !scheduler.timing.pending {
		t.Fatal("a change delivered during the prior pass was discarded on reopen")
	}
}

func TestMembershipChangeRequestsImmediateReopen(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	w := watchTiming{lastEventPass: base.Add(-watchEventGap)}
	w.changed(base, false)
	if w.ready(base) || !w.ready(base.Add(watchEventGap)) {
		t.Fatal("ordinary directory event bypassed debounce")
	}
	w.changed(base, true)
	if !w.ready(base) {
		t.Fatal("new mailbox waits for directory debounce; its first mail may be lost")
	}
}

type halfClosedWatch struct {
	changed chan string
	errors  chan error
	onceC   sync.Once
	onceE   sync.Once
}

func (h *halfClosedWatch) Events() <-chan string { return h.changed }
func (h *halfClosedWatch) Errors() <-chan error  { return h.errors }
func (h *halfClosedWatch) closeChanged()         { h.onceC.Do(func() { close(h.changed) }) }
func (h *halfClosedWatch) Close() {
	h.onceC.Do(func() { close(h.changed) })
	h.onceE.Do(func() { close(h.errors) })
}

func TestAgyReproClosedEventsSpinsAndStarvesFallback(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "spin-repro")
	if err != nil {
		t.Fatal(err)
	}
	state := board.Snapshot{BaseRoot: base}
	var currentWatch atomic.Pointer[halfClosedWatch]
	var timerCalls atomic.Int32
	var passes atomic.Int32
	firstTimer := make(chan struct{})
	var firstOnce sync.Once
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := &eventScheduler{
		run:  &syncRun{store: store, held: state},
		root: func() (boardContext, error) { return boardContext{BaseRoot: base, Root: base}, nil },
		open: func([]string) (directoryWatch, error) {
			w := &halfClosedWatch{changed: make(chan string, 4), errors: make(chan error, 4)}
			currentWatch.Store(w)
			return w, nil
		},
		acquire: func(context.Context) (board.Snapshot, error) {
			passes.Add(1)
			return state, nil
		},
		timer: func(time.Duration) (<-chan time.Time, func()) {
			n := timerCalls.Add(1)
			if n == 1 {
				firstOnce.Do(func() { close(firstTimer) })
			}
			if n >= 50 {
				cancel()
			}
			return make(chan time.Time), func() {}
		},
	}
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	<-firstTimer
	// Close ONLY the changed channel after rebuild has installed the watch.
	currentWatch.Load().closeChanged()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		cancel()
		<-done
	}
	if got := timerCalls.Load(); got >= 50 {
		t.Fatalf("REPRODUCED P0: closed s.events spun %d loop iterations without clearing s.events (passes=%d)", got, passes.Load())
	}
}

func TestAgyReproWatchDirectoriesMissesDialogAndPresenceOnExistingSeat(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sessionRoot := filepath.Join(base, "session1")
	mailbox := filepath.Join(sessionRoot, "agents", "worker")
	for _, dir := range []string{"inbox/new", "inbox/cur", "outbox/sent", "receipts"} {
		if err := os.MkdirAll(filepath.Join(mailbox, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	reqDir := filepath.Join(t.TempDir(), "store")
	if err := os.MkdirAll(filepath.Join(reqDir, refreshRequestDir), 0o700); err != nil {
		t.Fatal(err)
	}
	state := board.Snapshot{
		BaseRoot: base,
		Input: board.Input{Results: []board.NamedResult{{
			Name: "amq",
			Result: board.Result{
				AMQ:    &board.AMQContext{Sessions: []board.SessionInfo{{Name: "session1", Path: sessionRoot}}},
				Roster: []board.RosterEntry{{Session: "session1", Handle: "worker", ValidHandle: true}},
			},
		}}},
	}
	dirs, err := WatchDirectories(state, boardContext{BaseRoot: base, Root: base}, reqDir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := dirwatch.Open(dirs.Paths)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()

	if err := os.WriteFile(filepath.Join(mailbox, ".wake.dialog"), []byte(`{"state":"open"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mailbox, "presence.json"), []byte(`{"status":"working"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-w.Changed():
		t.Logf("observed event at %s", p)
	case <-time.After(300 * time.Millisecond):
		t.Fatalf("REPRODUCED P1: creating .wake.dialog and presence.json in %s produced ZERO events (watched: %v)", mailbox, dirs.Paths)
	}
}

func TestAgyReproBurstClobbersNextPassAndBreaksSlidingDebounce(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "debounce-repro")
	if err != nil {
		t.Fatal(err)
	}
	state := board.Snapshot{BaseRoot: base}
	var mu sync.Mutex
	curTime := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curTime
	}
	setNow := func(at time.Time) {
		mu.Lock()
		curTime = at
		mu.Unlock()
	}

	var active atomic.Pointer[fakeDirectoryWatch]
	var passes atomic.Int32
	timerCh := make(chan chan time.Time, 8)
	var timerDelay time.Duration

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := &eventScheduler{
		run:  &syncRun{store: store, held: state},
		now:  getNow,
		root: func() (boardContext, error) { return boardContext{BaseRoot: base, Root: base}, nil },
		open: func([]string) (directoryWatch, error) {
			w := &fakeDirectoryWatch{changed: make(chan string, 8), errors: make(chan error, 8)}
			active.Store(w)
			return w, nil
		},
		acquire: func(context.Context) (board.Snapshot, error) {
			passes.Add(1)
			return state, nil
		},
		timer: func(d time.Duration) (<-chan time.Time, func()) {
			mu.Lock()
			timerDelay = d
			mu.Unlock()
			ch := make(chan time.Time, 1)
			timerCh <- ch
			return ch, func() {}
		},
	}

	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()

	// Wait for initial pass (t=0) to finish and arm timer.
	<-timerCh
	if got := passes.Load(); got != 1 {
		t.Fatalf("expected 1 initial pass, got %d", got)
	}

	// Event 1 at t = 1m00s -> debounceUntil = 1m05s.
	setNow(curTime.Add(time.Minute))
	active.Load().changed <- filepath.Join(base, "agents", "a", "inbox", "new")
	<-timerCh

	// Event 2 at t = 1m04s (4s later) -> debounceUntil should slide to 1m09s (delay 5s).
	setNow(getNow().Add(4 * time.Second))
	active.Load().changed <- filepath.Join(base, "agents", "a", "inbox", "new")
	t2 := <-timerCh

	mu.Lock()
	gotDelay := timerDelay
	mu.Unlock()

	// Fire the timer at t = 1m05s (only 1s after Event 2!).
	setNow(getNow().Add(1 * time.Second))
	t2 <- getNow()
	<-timerCh

	cancel()
	<-done

	if gotDelay != watchDebounce || passes.Load() == 2 {
		t.Fatalf("REPRODUCED P1: event 2 at t+4s did NOT slide debounce to 5s (timerDelay=%s, passes at t+5s=%d)", gotDelay, passes.Load())
	}
}

func TestAgyReproStartupRunsFloorBeforeInitialAcquire(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "floor-startup-repro")
	if err != nil {
		t.Fatal(err)
	}
	oldHeld := board.Snapshot{BaseRoot: base, Generation: 1}
	newState := board.Snapshot{BaseRoot: base, Generation: 2}
	var order []string
	var mu sync.Mutex
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := &eventScheduler{
		run:  &syncRun{store: store, held: oldHeld},
		root: func() (boardContext, error) { return boardContext{BaseRoot: base, Root: base}, nil },
		open: func([]string) (directoryWatch, error) {
			return &fakeDirectoryWatch{changed: make(chan string, 4), errors: make(chan error, 4)}, nil
		},
		acquire: func(context.Context) (board.Snapshot, error) {
			mu.Lock()
			order = append(order, "acquire->gen2")
			mu.Unlock()
			return newState, nil
		},
		floor: &floorNotifier{
			report: func(_ context.Context, st board.Snapshot, _ error) (board.NotifyReport, error) {
				mu.Lock()
				if st.Generation == 1 {
					order = append(order, "floor(old-gen1)")
				} else {
					order = append(order, "floor(new-gen2)")
				}
				mu.Unlock()
				return board.NotifyReport{Evaluated: true}, nil
			},
		},
		timer: func(time.Duration) (<-chan time.Time, func()) {
			cancel()
			return make(chan time.Time), func() {}
		},
	}
	s.await(ctx)
	if len(order) > 0 && order[0] == "floor(old-gen1)" {
		t.Fatalf("REPRODUCED P2: floor.pass ran on stale pre-acquire held snapshot before initial acquire: %v", order)
	}
}
