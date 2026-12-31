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
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestWatchTimingKeepsTheEventWindowAndSlowFloor(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	s := watchTiming{lastEventPass: base}
	s.changed(base.Add(6*time.Second), false)
	if s.ready(base.Add(10*time.Second)) || s.ready(base.Add(16*time.Second)) {
		t.Fatal("event wait ignored either debounce or the event gap")
	}
	if got := s.next(); !got.Equal(base.Add(watchEventGap)) {
		t.Fatalf("burst timing %s", got)
	}
	s = watchTiming{lastEventPass: base.Add(-watchEventGap)}
	s.changed(base, false)
	if !s.ready(base.Add(watchDebounce)) || !s.next().Equal(base.Add(watchDebounce)) {
		t.Fatal("a quiet event did not request its debounced pass")
	}
}

// Only the validated human inbox gets the owner fast path.
func TestWatchDirectoriesMarksOnlyOwnerInboxes(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, handle := range []string{thread.HumanHandle, "worker"} {
		for _, dir := range []string{"inbox/new", "inbox/cur", "outbox/sent", "receipts"} {
			if err := os.MkdirAll(filepath.Join(base, "agents", handle, dir), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	state := board.Snapshot{BaseRoot: base, Input: board.Input{Results: []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ:    &board.AMQContext{Sessions: []board.SessionInfo{{Path: base}}},
		Roster: []board.RosterEntry{{Handle: thread.HumanHandle, ValidHandle: true}, {Handle: "worker", ValidHandle: true}},
	}}}}}
	dirs, err := WatchDirectories(state, boardContext{BaseRoot: base, Root: base}, "/store")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{fsq.AgentInboxNew(base, thread.HumanHandle), fsq.AgentInboxCur(base, thread.HumanHandle)}
	if len(dirs.OwnerInboxes) != len(want) {
		t.Fatalf("owner inboxes = %v", dirs.OwnerInboxes)
	}
	for _, path := range want {
		if !dirs.OwnerInboxes[path] {
			t.Fatalf("missing owner inbox %s", path)
		}
	}
	if dirs.OwnerInboxes[fsq.AgentInboxNew(base, "worker")] {
		t.Fatal("worker inbox received the owner fast path")
	}
}

// An owner burst joins the debounce of the first pending event; a following ordinary event keeps its gap.
func TestWatchTimingOwnerMailSkipsOnlyEventGap(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	timing := watchTiming{lastEventPass: base}
	timing.changed(base.Add(time.Second), false)
	timing.ownerChanged(base.Add(2 * time.Second))
	timing.ownerChanged(base.Add(3 * time.Second))
	if timing.ready(base.Add(5*time.Second)) || !timing.next().Equal(base.Add(6*time.Second)) {
		t.Fatal("owner burst bypassed its debounce")
	}
	if !timing.ready(base.Add(6 * time.Second)) {
		t.Fatal("owner event retained the ordinary event gap")
	}
	timing.pending, timing.ownerFast, timing.lastEventPass = false, false, base.Add(8*time.Second)
	timing.changed(base.Add(9*time.Second), false)
	if timing.ready(base.Add(14 * time.Second)) {
		t.Fatal("ordinary event reused the owner fast path")
	}
	if !timing.ready(base.Add(68 * time.Second)) {
		t.Fatal("ordinary event lost its normal gap")
	}
}

func TestWatchDirectoriesFlatTracksAndNewSeats(t *testing.T) {
	t.Parallel()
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

// Fleet regression: creating an absent wake marker must reach its mailbox's
// existing parent watch rather than disappear into an optional missing path.
func TestWatchDirectoriesAbsentDialogUsesExistingMailbox(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mailbox := filepath.Join(base, "agents", "lead")
	if err := os.MkdirAll(filepath.Join(mailbox, "inbox", "new"), 0o700); err != nil {
		t.Fatal(err)
	}
	state := board.Snapshot{BaseRoot: base, Input: board.Input{Results: []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ:    &board.AMQContext{Sessions: []board.SessionInfo{{Path: base}}},
		Roster: []board.RosterEntry{{Handle: "lead", ValidHandle: true}},
	}}}}}
	dirs, err := WatchDirectories(state, boardContext{BaseRoot: base, Root: base}, "/store")
	if err != nil {
		t.Fatal(err)
	}
	if !dirs.Mailboxes[mailbox] || !slices.Contains(dirs.Paths, mailbox) || slices.Contains(dirs.Paths, filepath.Join(mailbox, ".wake.dialog")) {
		t.Fatalf("absent marker watch paths = %v, mailbox membership = %v", dirs.Paths, dirs.Mailboxes)
	}
}

func TestWatchDirectoriesRefusesUnknownAndDetachedMailboxes(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
		for len(f.changed) > 0 {
			<-f.changed
		}
		close(f.changed)
		close(f.errors)
	}
}

func TestEventSchedulerKeepsUnchangedDirectoriesAndReopensOnMembership(t *testing.T) {
	t.Parallel()
	state := board.Snapshot{BaseRoot: t.TempDir()}
	root, err := filepath.EvalSymlinks(state.BaseRoot)
	if err != nil {
		t.Fatal(err)
	}
	state.BaseRoot = root
	identity, err := fsq.StableTreeIdentity(root)
	state.BaseRootID = identity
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
		root: func() (boardContext, error) {
			return boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: identity, BaseRootID: identity}, nil
		}}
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
	if len(watches) != 1 {
		t.Fatal("unchanged directories closed the watcher")
	}
	first := watches[0]
	first.changed <- filepath.Join(root, "agents", "quiet-seat", "inbox", "new")
	scheduler.changed(filepath.Join(root, "agents", "quiet-seat", "inbox", "new"))
	if err := scheduler.rebuild(state); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"inbox/new", "inbox/cur", "outbox/sent", "receipts"} {
		if err := os.MkdirAll(filepath.Join(root, "agents", "quiet-seat", dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ:    &board.AMQContext{Sessions: []board.SessionInfo{{Path: root}}},
		Roster: []board.RosterEntry{{Handle: "quiet-seat", ValidHandle: true}},
	}}}
	first.changed <- filepath.Join(root, "agents")
	if err := scheduler.rebuild(state); err != nil {
		t.Fatal(err)
	}
	if len(watches) != 2 || first.closed.Load() != 1 || watches[1].closed.Load() != 0 {
		t.Fatalf("unchanged watches were replaced or changed watches retained: %+v", watches)
	}
	if !scheduler.timing.pending {
		t.Fatal("a change delivered during the prior pass was discarded on reopen")
	}
}

func TestWatchFilterDropsHeartbeatButKeepsNoteChange(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mailbox := filepath.Join(root, "agents", "worker")
	if err := os.MkdirAll(mailbox, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mailbox, "presence.json"), []byte(`{"last_seen":"before","status":"busy","note":"working"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &eventScheduler{run: &syncRun{held: board.Snapshot{BaseRoot: root, Input: board.Input{Results: []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Path: root}}}, Roster: []board.RosterEntry{{Handle: "worker", ValidHandle: true}},
	}}}}}}, now: time.Now}
	dirs, err := WatchDirectories(s.run.held, boardContext{BaseRoot: root, Root: root}, filepath.Join(root, "extensions", "board"))
	if err != nil {
		t.Fatal(err)
	}
	s.mailboxes, s.mailboxFacts = dirs.Mailboxes, map[string]mailboxFacts{mailbox: {}}
	facts, err := readMailboxFacts(mailbox)
	if err != nil {
		t.Fatal(err)
	}
	s.mailboxFacts[mailbox] = facts
	if err := os.WriteFile(filepath.Join(mailbox, "presence.json"), []byte(`{"last_seen":"after","status":"busy","note":"working"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.changed(mailbox)
	if s.timing.pending {
		t.Fatal("a last_seen-only heartbeat requested a full pass")
	}
	if err := os.WriteFile(filepath.Join(mailbox, "presence.json"), []byte(`{"last_seen":"after","status":"busy","note":"done"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.changed(mailbox)
	if !s.timing.pending {
		t.Fatal("a presence note change did not request a pass")
	}
}

// Review finding on b0eccf42: a note written during acquire was absorbed
// into a post-acquire baseline, dropping its queued event.
func TestWatchNoteChangeDuringAcquisitionRequestsNextPass(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	mailbox := filepath.Join(state.BaseRoot, "agents", "worker")
	for _, dir := range []string{"inbox/new", "inbox/cur", "outbox/sent", "receipts"} {
		if err := os.MkdirAll(filepath.Join(mailbox, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(mailbox, "presence.json"), []byte(`{"note":"before"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ:    &board.AMQContext{Sessions: []board.SessionInfo{{Path: state.BaseRoot}}},
		Roster: []board.RosterEntry{{Handle: "worker", ValidHandle: true}},
	}}}
	s.run.held = state
	watch := &fakeDirectoryWatch{changed: make(chan string, 1), errors: make(chan error)}
	s.open = func([]string) (directoryWatch, error) { return watch, nil }
	s.root = func() (boardContext, error) {
		return boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: state.BaseRootID, BaseRootID: state.BaseRootID}, nil
	}
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	s.now = func() time.Time { return time.Unix(0, now.Load()) }
	s.timer = func(delay time.Duration) (<-chan time.Time, func()) {
		tick := make(chan time.Time, 1)
		at := now.Load()
		go func() {
			time.Sleep(time.Millisecond)
			tick <- time.Unix(0, at)
			now.Add(int64(delay))
		}()
		return tick, func() {}
	}
	second := make(chan struct{})
	passes := atomic.Int32{}
	s.acquire = func(context.Context) (board.Snapshot, error) {
		if passes.Add(1) == 1 {
			if err := os.WriteFile(filepath.Join(mailbox, "presence.json"), []byte(`{"note":"after"}`), 0o600); err != nil {
				t.Error(err)
			}
			watch.changed <- mailbox
		}
		if passes.Load() == 2 {
			if !s.timing.pending {
				t.Error("the second pass was not requested by the in-flight note change")
			}
			close(second)
		}
		return state, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	select {
	case <-second:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("the in-flight note change did not request another pass")
	}
	cancel()
	<-done
}

// The scheduler acquires owner mail on the first debounce, not after a minute.
func TestOwnerMailRequestsSecondPassInsideDebounce(t *testing.T) {
	s, state := newWatchFixture(t, nil)
	for _, dir := range []string{"inbox/new", "inbox/cur", "outbox/sent", "receipts"} {
		if err := os.MkdirAll(filepath.Join(state.BaseRoot, "agents", thread.HumanHandle, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ:    &board.AMQContext{Sessions: []board.SessionInfo{{Path: state.BaseRoot}}},
		Roster: []board.RosterEntry{{Handle: thread.HumanHandle, ValidHandle: true}},
	}}}
	s.run.held = state
	watch := &fakeDirectoryWatch{changed: make(chan string, 1), errors: make(chan error)}
	s.open = func([]string) (directoryWatch, error) { return watch, nil }
	s.root = func() (boardContext, error) {
		return boardContext{BaseRoot: state.BaseRoot, Root: state.BaseRoot, RootID: state.BaseRootID, BaseRootID: state.BaseRootID}, nil
	}
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	s.now = func() time.Time { return time.Unix(0, now.Load()) }
	type pendingTimer struct {
		wait time.Duration
		tick chan time.Time
	}
	armed := make(chan pendingTimer)
	s.timer = func(wait time.Duration) (<-chan time.Time, func()) {
		timer := pendingTimer{wait: wait, tick: make(chan time.Time, 1)}
		armed <- timer
		return timer.tick, func() {}
	}
	second := make(chan struct{})
	var passes atomic.Int32
	s.acquire = func(context.Context) (board.Snapshot, error) {
		if passes.Add(1) == 1 {
			s.timing.lastEventPass = s.now()
			watch.changed <- fsq.AgentInboxNew(state.BaseRoot, thread.HumanHandle)
		} else {
			close(second)
		}
		return state, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	nextTimer := func() pendingTimer {
		t.Helper()
		select {
		case timer := <-armed:
			return timer
		case <-time.After(time.Second):
			cancel()
			t.Fatal("scheduler did not arm its timer")
			return pendingTimer{}
		}
	}
	nextTimer() // Initial slow-pass timer; owner mail interrupts it.
	ownerTimer := nextTimer()
	if ownerTimer.wait != watchDebounce {
		cancel()
		t.Fatalf("owner mail wait = %s, want %s", ownerTimer.wait, watchDebounce)
	}
	at := time.Unix(0, now.Add(int64(ownerTimer.wait)))
	ownerTimer.tick <- at
	select {
	case <-second:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("owner mail did not request a second pass")
	}
	nextTimer() // The second pass starts another slow-pass timer.
	watch.changed <- fsq.AgentOutboxSent(state.BaseRoot, thread.HumanHandle)
	ordinaryTimer := nextTimer()
	if ordinaryTimer.wait <= watchDebounce {
		cancel()
		t.Fatalf("ordinary event after owner mail retained the fast path: %s", ordinaryTimer.wait)
	}
	cancel()
	<-done
}

func TestMembershipChangeRequestsImmediateReopen(t *testing.T) {
	t.Parallel()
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

func TestClosedWatchStopsTheSelectCase(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	var current atomic.Pointer[fakeDirectoryWatch]
	var passes atomic.Int32
	s.open = func([]string) (directoryWatch, error) {
		w := &fakeDirectoryWatch{changed: make(chan string), errors: make(chan error)}
		current.Store(w)
		return w, nil
	}
	s.acquire = func(context.Context) (board.Snapshot, error) {
		passes.Add(1)
		return state, nil
	}
	request := make(chan struct{})
	var once sync.Once
	s.timer = func(time.Duration) (<-chan time.Time, func()) {
		once.Do(func() { close(request) })
		return make(chan time.Time), func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	<-request
	current.Load().Close()
	select {
	case <-done:
		t.Fatal("scheduler returned instead of recovering the watch")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("terminal cancel did not close the scheduler")
	}
	if got := passes.Load(); got != 1 {
		t.Fatalf("closed stream produced %d passes, want only startup", got)
	}
}

func TestWatchesIncludePresenceAndDialog(t *testing.T) {
	t.Parallel()
	s, state := newWatchFixture(t, nil)
	root := state.BaseRoot
	mailbox := filepath.Join(root, "agents", "worker")
	for _, dir := range []string{"inbox/new", "inbox/cur", "outbox/sent", "receipts"} {
		if err := os.MkdirAll(filepath.Join(mailbox, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	state.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{
		AMQ:    &board.AMQContext{Sessions: []board.SessionInfo{{Path: root}}},
		Roster: []board.RosterEntry{{Handle: "worker", ValidHandle: true}},
	}}}
	dirs, err := WatchDirectories(state, boardContext{BaseRoot: root, Root: root}, s.run.store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirs.Requests, 0o700); err != nil {
		t.Fatal(err)
	}
	watch, err := dirwatch.Open(dirs.Paths)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watch.Close() }()
	if err := os.WriteFile(filepath.Join(mailbox, ".wake.dialog"), []byte(`{"state":"open"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mailbox, "presence.json"), []byte(`{"status":"working"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-watch.Changed():
	case <-time.After(2 * time.Second):
		t.Fatal("presence and dialog writes produced no native events")
	}
}

func TestEventBurstWhilePassRunsCoalesces(t *testing.T) {
	t.Parallel()
	s, initial := newWatchFixture(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var active atomic.Pointer[fakeDirectoryWatch]
	started := make(chan struct{})
	resume := make(chan struct{})
	second := make(chan struct{})
	passes := atomic.Int32{}
	s.open = func([]string) (directoryWatch, error) {
		w := &fakeDirectoryWatch{changed: make(chan string, 64), errors: make(chan error)}
		active.Store(w)
		return w, nil
	}
	s.acquire = func(context.Context) (board.Snapshot, error) {
		if passes.Add(1) == 2 {
			close(second)
		}
		select {
		case <-started:
		default:
			close(started)
			<-resume
		}
		return initial, nil
	}
	done := make(chan int, 1)
	go func() { done <- s.await(ctx) }()
	<-started
	for i := 0; i < 50; i++ {
		active.Load().changed <- filepath.Join(initial.BaseRoot, "agents")
	}
	close(resume)
	select {
	case <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("the pending burst did not run exactly one follow-up pass")
	}
	cancel()
	// CI: the last pass still wrote in the folder that the test removes.
	<-done
	if got := passes.Load(); got != 2 {
		t.Fatalf("burst produced %d passes", got)
	}
}
