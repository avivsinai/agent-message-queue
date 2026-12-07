package swarm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type fsnotifyRefresher struct {
	mu         sync.Mutex
	settles    int
	arms       int
	replaced   bool
	armHeld    bool
	leakedArms int
	onFirstArm func()
	onHeldArm  func()
	onReplace  func()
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
	held := !first && r.armHeld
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
