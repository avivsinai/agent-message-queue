package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestWatchTimingKeepsTheEventWindowAndSlowFloor(t *testing.T) {
	base := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	s := watchTiming{lastEventPass: base}
	s.changed(base.Add(6*time.Second), false)
	if s.ready(base.Add(10*time.Second)) || s.ready(base.Add(16*time.Second)) {
		t.Fatal("event wait ignored either debounce or the event gap")
	}
	if got := s.next(base.Add(watchSlowPass)); !got.Equal(base.Add(watchEventGap)) {
		t.Fatalf("burst timing %s", got)
	}
	s.lastEventPass = base.Add(-watchEventGap)
	s.changed(base, false)
	if !s.ready(base.Add(watchDebounce)) || !s.next(base.Add(watchSlowPass)).Equal(base.Add(watchDebounce)) {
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
	if err := os.MkdirAll(filepath.Join(base, "sessions", "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	makeMailbox(filepath.Join(base, "sessions", "work"), "worker")
	state := board.Snapshot{BaseRoot: base, Input: board.Input{Results: []board.NamedResult{{
		Name: "amq", Result: board.Result{
			AMQ:    &board.AMQContext{Sessions: []board.SessionInfo{{Name: "work", Path: filepath.Join(base, "sessions", "work")}}},
			Roster: []board.RosterEntry{{Handle: "lead", ValidHandle: true}, {Session: "work", Handle: "worker", ValidHandle: true}},
		},
	}}}}
	state.Input.Results[0].Result.Roster = append(state.Input.Results[0].Result.Roster, board.RosterEntry{Handle: "quiet-seat", ValidHandle: true})
	dirs, err := WatchDirectories(state, boardContext{BaseRoot: base, Root: base}, "/store")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(base, "agents"), filepath.Join(base, "agents", "lead", "inbox", "cur"), filepath.Join(base, "agents", "quiet-seat", "inbox", "new"), filepath.Join(base, "sessions", "work", "agents", "worker", "outbox", "sent"), "/store/" + refreshRequestDir} {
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
		Name: "amq", Result: board.Result{AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "external", Path: filepath.Join(base, "external")}}}, Roster: []board.RosterEntry{{Handle: "x", ValidHandle: true}, {Session: "external", Handle: "x", ValidHandle: true}}},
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

func TestEventBurstWhilePassRunsCoalesces(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "burst-test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	initial := board.Snapshot{BaseRoot: base}
	var active atomic.Pointer[fakeDirectoryWatch]
	started := make(chan struct{})
	resume := make(chan struct{})
	second := make(chan struct{})
	opens := atomic.Int32{}
	passes := atomic.Int32{}
	scheduler := &eventScheduler{
		run:  &syncRun{store: store, held: initial},
		root: func() (boardContext, error) { return boardContext{BaseRoot: base, Root: base}, nil },
		open: func([]string) (directoryWatch, error) {
			if opens.Add(1) >= 3 {
				close(second)
			}
			w := &fakeDirectoryWatch{changed: make(chan string, 64), errors: make(chan error)}
			active.Store(w)
			return w, nil
		},
		acquire: func(context.Context) (board.Snapshot, error) {
			passes.Add(1)
			select {
			case <-started:
			default:
				close(started)
				<-resume
			}
			return initial, nil
		},
	}
	go func() { scheduler.await(ctx) }()
	<-started
	for i := 0; i < 50; i++ {
		active.Load().changed <- filepath.Join(base, "agents")
	}
	close(resume)
	select {
	case <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("the pending burst did not run exactly one follow-up pass")
	}
	cancel()
	if got := passes.Load(); got != 2 {
		t.Fatalf("burst produced %d passes", got)
	}
}
