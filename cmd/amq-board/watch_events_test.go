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
	if s.ready(base.Add(10*time.Second), base) || s.ready(base.Add(16*time.Second), base) {
		t.Fatal("event wait ignored either debounce or the event gap")
	}
	if got := s.next(base.Add(watchSlowPass)); !got.Equal(base.Add(watchEventGap)) {
		t.Fatalf("burst timing %s", got)
	}
	s.lastEventPass = base.Add(-watchEventGap)
	s.changed(base, false)
	if !s.ready(base.Add(watchDebounce), base) || !s.next(base.Add(watchSlowPass)).Equal(base.Add(watchDebounce)) {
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
	if err := os.MkdirAll(filepath.Join(base, "sessions", "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	makeMailbox(filepath.Join(base, "sessions", "work"), "worker")
	state := board.Snapshot{BaseRoot: base, Input: board.Input{Results: []board.NamedResult{{Name: "amq", Result: board.Result{AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "work", Path: filepath.Join(base, "sessions", "work")}}}}}}}, Messages: map[string]board.Message{
		"a": {Copies: []board.MessageCopy{{Root: base, Agents: []string{"lead"}}}},
		"b": {Copies: []board.MessageCopy{{Root: filepath.Join(base, "sessions", "work"), Agents: []string{"worker"}}}},
	}}
	dirs, err := WatchDirectories(state, boardContext{BaseRoot: base, Root: base}, "/store")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(base, "agents"), filepath.Join(base, "agents", "lead", "inbox", "cur"), filepath.Join(base, "sessions", "work", "agents", "worker", "outbox", "sent"), "/store/" + refreshRequestDir} {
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
	state := board.Snapshot{BaseRoot: base, Messages: map[string]board.Message{
		"external": {Copies: []board.MessageCopy{{Root: filepath.Join(base, "external"), Agents: []string{"x"}}}},
	}}
	if _, err := WatchDirectories(state, boardContext{BaseRoot: base, Root: base}, "/store"); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("outside root accepted: %v", err)
	}
	state.Messages["external"].Copies[0].Root = base
	state.Messages["external"].Copies[0].Agents[0] = "OWNER"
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
func (f *fakeDirectoryWatch) Close()                { f.closed.Add(1) }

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
		watch := &fakeDirectoryWatch{changed: make(chan string), errors: make(chan error)}
		watches = append(watches, watch)
		return watch, nil
	}
	if err := scheduler.rebuild(state); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.rebuild(state); err != nil {
		t.Fatal(err)
	}
	if len(watches) != 2 || watches[0].closed.Load() != 1 {
		t.Fatalf("old directory descriptors not closed before reopen: %+v", watches)
	}
}

func TestMembershipChangeRequestsImmediateReopen(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	w := watchTiming{lastEventPass: base.Add(-watchEventGap)}
	w.changed(base, false)
	if w.ready(base, time.Time{}) || !w.ready(base.Add(watchEventGap), time.Time{}) {
		t.Fatal("ordinary directory event bypassed debounce")
	}
	w.changed(base, true)
	if !w.ready(base, time.Time{}) {
		t.Fatal("new mailbox waits for directory debounce; its first mail may be lost")
	}
}
