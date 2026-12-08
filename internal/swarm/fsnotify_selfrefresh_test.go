package swarm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/fsnotify/fsnotify"
)

type fsnotifyRefresher struct {
	mu          sync.Mutex
	settles     int
	arms        int
	replaced    bool
	armHeld     bool
	leakedArms  int
	repeatArms  bool
	onFirstArm  func()
	onSecondArm func()
	onHeldArm   func()
	onReplace   func()
}

func (r *fsnotifyRefresher) processKey() string { return "" }

func (r *fsnotifyRefresher) settle() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settles++
	return nil
}
func (r *fsnotifyRefresher) armReady() (func(), error) {
	r.mu.Lock()
	if r.replaced {
		r.mu.Unlock()
		return nil, nil
	}
	r.arms++
	first := r.arms == 1 && r.onFirstArm != nil
	held := !r.repeatArms && !first && r.armHeld
	r.armHeld = !first
	r.mu.Unlock()
	if first {
		r.mu.Lock()
		r.armHeld = false
		r.mu.Unlock()
		r.onFirstArm()
		return nil, nil
	}
	if held {
		r.mu.Lock()
		r.leakedArms++
		r.mu.Unlock()
		if r.onHeldArm != nil {
			r.onHeldArm()
		}
		return nil, nil
	}
	if (r.arms == 2 || r.repeatArms) && r.onSecondArm != nil {
		r.onSecondArm()
	}
	return func() {
		r.mu.Lock()
		r.replaced = true
		r.armHeld = false
		r.mu.Unlock()
		if r.onReplace != nil {
			r.onReplace()
		}
	}, nil
}

func newFsnotifyFixture(t *testing.T) (root, tasks string) {
	t.Helper()
	_, tasks = setupTasksDir(t, t.Name())
	return t.TempDir(), tasks
}

func TestFsnotifyIdlePollAllowsRefresh(t *testing.T) {
	root, _ := newFsnotifyFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	refresh := &fsnotifyRefresher{}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			refresh.mu.Lock()
			armed := refresh.arms > 0
			refresh.mu.Unlock()
			if armed {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	replaced, err := bridgeWithFsnotify(ctx, BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, PollInterval: time.Hour}, map[string]string{}, map[string]bool{}, refresh, time.Millisecond)
	if err != nil || !replaced {
		t.Fatalf("idle watcher replaced=%v returned %v", replaced, err)
	}
	refresh.mu.Lock()
	arms := refresh.arms
	settles := refresh.settles
	refresh.mu.Unlock()
	t.Logf("idle watcher arms=%d settles=%d err=%v", arms, settles, err)
	if arms == 0 {
		t.Fatal("idle fsnotify never reached the refresh driver")
	}
}

func TestFsnotifyDeliversDebouncedTransitionBeforeReplace(t *testing.T) {
	root, tasks := newFsnotifyFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	refresh := &fsnotifyRefresher{}
	changed := make(chan struct{})
	refresh.onFirstArm = func() { close(changed) }
	refresh.onHeldArm = cancel
	refresh.onReplace = func() {
		entries, err := os.ReadDir(filepath.Join(root, "agents", "codex", "inbox", "new"))
		if err != nil {
			t.Error(err)
		} else if len(entries) != 1 {
			t.Errorf("inbox entries before replacement = %d, want one completed transition", len(entries))
		} else if data, err := os.ReadFile(filepath.Join(root, "agents", "codex", "inbox", "new", entries[0].Name())); err != nil || !strings.Contains(string(data), "task_completed") {
			t.Errorf("completed transition not visible before replacement: %q, %v", data, err)
		}
		cancel()
	}
	writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "assigned task", "status": TaskStatusInProgress, "assigned_to": "codex"})
	writeError := make(chan error, 1)
	go func() {
		select {
		case <-ctx.Done():
			writeError <- ctx.Err()
		case <-changed:
			err := CompleteTask(t.Name(), "one", "codex", "", nil)
			writeError <- err
		}
	}()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	states := map[string]string{"one": "in_progress:codex"}
	replaced, err := bridgeWithFsnotify(ctx, cfg, states, map[string]bool{"one": true}, refresh, 20*time.Millisecond)
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	refresh.mu.Lock()
	leakedArms := refresh.leakedArms
	refresh.mu.Unlock()
	if leakedArms != 0 {
		t.Fatalf("watcher event discarded %d armed replacement attempt(s) before delivery", leakedArms)
	}
	if !replaced {
		t.Fatalf("ready replacement did not occur: %v", err)
	}
	if err := <-writeError; err != nil {
		t.Fatal(err)
	}
}

// Bead agent-message-queue-xggl: fsnotify's default channel is unbuffered. Its
// len is zero while a backend sender is waiting to deliver. Under fsnotify
// delivery delayed by CI load, a refresh tick can arrive before the debounce.

// Observed in ci/build on PR 1968: the first arm's snapshot can still be
// stale. A task mutation before the replacement callback has no guaranteed
// watcher delivery at that moment, so the hand-off must poll after arming.
func TestFsnotifyReplacingPollsTaskWriterAtHandoff(t *testing.T) {
	root, tasks := newFsnotifyFixture(t)
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	writeTaskFile(t, tasks, "one.json", map[string]any{
		"id": "one", "title": "assigned task", "status": TaskStatusInProgress,
		"assigned_to": "codex",
	})
	completed := false
	refresh := &fsnotifyRefresher{repeatArms: true}
	refresh.onSecondArm = func() {
		completed = true
		if err := updateTaskRaw(t.Name(), "one", func(task map[string]any) error {
			task["status"] = TaskStatusCompleted
			task["status_by"] = "codex"
			task["status_at"] = "2026-12-08T20:00:00Z"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	refresh.onReplace = func() {
		entries, err := os.ReadDir(filepath.Join(root, "agents", "codex", "inbox", "new"))
		if err != nil || len(entries) != 1 {
			t.Errorf("inbox entries before replacement = %d, %v; want one completed transition", len(entries), err)
			return
		}
		data, err := os.ReadFile(filepath.Join(root, "agents", "codex", "inbox", "new", entries[0].Name()))
		if err != nil || !strings.Contains(string(data), "task_completed") {
			t.Errorf("completed transition not visible before replacement: %q, %v", data, err)
		}
	}
	replaced, err := refreshTaskHandoff(
		BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root},
		map[string]string{"one": "in_progress:codex"}, map[string]bool{"one": true},
		refresh, &testTaskWatcher{events: make(chan fsnotify.Event), done: make(chan struct{})}, func() {})
	if err != nil || !replaced {
		t.Fatalf("replacement = %v, %v; want true, nil", replaced, err)
	}
	if !completed {
		t.Fatal("the in-flight task mutation never ran")
	}
}

func TestFsnotifyPolledBeforeDelayedWatcherDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, tasks := newFsnotifyFixture(t)
		ctx := t.Context()
		if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
			t.Fatal(err)
		}
		writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "assigned task", "status": TaskStatusInProgress, "assigned_to": "codex"})
		watcher := &testTaskWatcher{events: make(chan fsnotify.Event), errors: make(chan error), done: make(chan struct{})}
		refresh := &fsnotifyRefresher{}
		release := make(chan struct{})
		timepointReached := make(chan struct{})
		refresh.onFirstArm = func() {
			if err := CompleteTask(t.Name(), "one", "codex", "", nil); err != nil {
				t.Error(err)
			}
			go func() { watcher.send(fsnotify.Event{Name: filepath.Join(tasks, "one.json"), Op: fsnotify.Write}) }()
			close(timepointReached)
			<-release
		}
		refresh.onReplace = func() {
			entries, err := os.ReadDir(filepath.Join(root, "agents", "codex", "inbox", "new"))
			if err != nil || len(entries) != 1 {
				t.Errorf("inbox before replacement: %d entries, %v; want one completed transition (arms=%d)", len(entries), err, refresh.arms)
				return
			}
			data, err := os.ReadFile(filepath.Join(root, "agents", "codex", "inbox", "new", entries[0].Name()))
			if err != nil || !strings.Contains(string(data), "task_completed") {
				t.Errorf("completed transition not visible before replacement: %q, %v", data, err)
			}
		}
		tick := make(chan time.Time, 1)
		tick <- time.Now()
		reading := make(chan struct{})
		ticker := &testTicker{ticks: tick, firstRead: reading}
		done := make(chan error, 1)
		go func() {
			_, err := bridgeWithTaskWatcher(ctx, BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}, map[string]string{"one": "in_progress:codex"}, map[string]bool{"one": true}, refresh, ticker, watcher)
			done <- err
		}()
		<-reading
		<-timepointReached
		close(release)
		tick <- time.Now()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

type testTaskWatcher struct {
	events chan fsnotify.Event
	errors chan error
	done   chan struct{}
}

func (w *testTaskWatcher) Events() <-chan fsnotify.Event { return w.events }
func (w *testTaskWatcher) Errors() <-chan error          { return w.errors }
func (w *testTaskWatcher) Close() error                  { close(w.done); return nil }
func (w *testTaskWatcher) send(event fsnotify.Event) {
	select {
	case w.events <- event:
	case <-w.done:
	}
}

type testTicker struct {
	ticks     chan time.Time
	firstRead chan struct{}
	once      sync.Once
}

func (*testTicker) Stop() {}
func (t *testTicker) C() <-chan time.Time {
	t.once.Do(func() { close(t.firstRead) })
	return t.ticks
}
