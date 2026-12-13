package swarm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func startBridgeForTest(t *testing.T, cfg BridgeConfig, completed <-chan struct{}) (chan struct{}, chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	refresh := &settleEventRefresher{bridgeRefresher: newBridgeRefresher(cfg), ready: ready, completed: completed, cancel: cancel}
	done := make(chan error, 1)
	go func() { done <- runBridge(ctx, cfg, refresh) }()
	return ready, done, cancel
}

func waitBridgeReady(t *testing.T, ready chan struct{}, done chan error) {
	t.Helper()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("bridge stopped before startup completed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("bridge startup did not complete within 5s")
	}
}

func stopBridgeForTest(t *testing.T, done chan error, cancel context.CancelFunc) {
	t.Helper()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("bridge stop = %v, want context cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bridge did not stop within 5s")
	}
}

func baselineBridgeForTest(t *testing.T, cfg BridgeConfig) {
	t.Helper()
	store, _, _, resume, err := openBridgeState(cfg)
	if err != nil || resume {
		t.Fatalf("first state open: resume = %v, err = %v", resume, err)
	}
	states, deps, err := initialScan(cfg)
	if err != nil {
		t.Fatal(err)
	}
	store.save(states, deps)
	if store.dirty {
		t.Fatalf("baseline did not save: %s", store.path)
	}
}

func resumeBridgeForTest(t *testing.T, cfg BridgeConfig) {
	t.Helper()
	store, states, deps, resume, err := openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("resume state open: resume = %v, err = %v", resume, err)
	}
	cfg.state = store
	processPollEvents(cfg, states, deps)
	processPollEvents(cfg, states, deps)
}

func bridgeMessagesForTest(t *testing.T, root, handle string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "agents", handle, "inbox", "new"))
	if err != nil {
		t.Fatal(err)
	}
	messages := make([]string, 0, len(entries))
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(root, "agents", handle, "inbox", "new", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, string(data))
	}
	return messages
}

func TestBridgeRestartDeliversCompletionDuringDowntime(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "downtime completion", "status": TaskStatusInProgress, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, UsePoll: true, PollInterval: 5 * time.Millisecond}
	ready, done, cancel := startBridgeForTest(t, cfg, nil)
	waitBridgeReady(t, ready, done)
	stopBridgeForTest(t, done, cancel)
	if err := CompleteTask(t.Name(), "one", "codex", "", map[string]any{"ci_status": "green"}); err != nil {
		t.Fatal(err)
	}
	completed := make(chan struct{})
	close(completed)
	_, done, _ = startBridgeForTest(t, cfg, completed)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("restart = %v, want stop after catch-up", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("restart did not deliver its downtime completion within 5s")
	}
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 1 || !strings.Contains(messages[0], "task_completed") || !strings.Contains(messages[0], `"ci_status": "green"`) {
		t.Fatalf("restart messages = %q, want one completion with evidence", messages)
	}
}

func TestBridgeResumeDeliversChangedStatesOnlyOnce(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTasksJSON(t, tasks, []map[string]any{
		{"id": "assign", "title": "assignment", "status": TaskStatusPending},
		{"id": "fail", "title": "failure", "status": TaskStatusInProgress, "assigned_to": "codex"},
		{"id": "block", "title": "blocked", "status": TaskStatusInProgress, "assigned_to": "codex"},
		{"id": "dep", "title": "dependency", "status": TaskStatusInProgress, "assigned_to": "codex"},
		{"id": "unblock", "title": "dependent", "status": TaskStatusPending, "depends_on": []any{"dep"}},
	})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	baselineBridgeForTest(t, cfg)
	writeTasksJSON(t, tasks, []map[string]any{
		{"id": "assign", "title": "assignment", "status": TaskStatusInProgress, "assigned_to": "codex"},
		{"id": "fail", "title": "failure", "status": TaskStatusFailed, "assigned_to": "codex", "failure_reason": "tests are red"},
		{"id": "block", "title": "blocked", "status": TaskStatusBlocked, "assigned_to": "codex", "block_reason": "waiting on API"},
		{"id": "dep", "title": "dependency", "status": TaskStatusCompleted, "assigned_to": "codex"},
		{"id": "unblock", "title": "dependent", "status": TaskStatusPending, "depends_on": []any{"dep"}},
	})
	resumeBridgeForTest(t, cfg)
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 5 {
		t.Fatalf("resume delivered %d messages, want five changed states: %q", len(messages), messages)
	}
	joined := strings.Join(messages, "\n")
	for _, want := range []string{"task_assigned", "task_failed", "tests are red", "task_blocked", "waiting on API", "task_completed", "task_unblocked"} {
		if !strings.Contains(joined, want) {
			t.Errorf("resume messages do not contain %q: %q", want, joined)
		}
	}
}

func TestBridgeFirstRunDoesNotDeliverHistory(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "old.json", map[string]any{"id": "old", "title": "old completion", "status": TaskStatusCompleted, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, UsePoll: true, PollInterval: time.Hour}
	ready, done, cancel := startBridgeForTest(t, cfg, nil)
	waitBridgeReady(t, ready, done)
	stopBridgeForTest(t, done, cancel)
	if messages := bridgeMessagesForTest(t, root, "codex"); len(messages) != 0 {
		t.Fatalf("first run delivered historical backlog: %q", messages)
	}
}

func TestBridgeCorruptStateResetsAndRuns(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "old.json", map[string]any{"id": "old", "title": "old completion", "status": TaskStatusCompleted, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, UsePoll: true, PollInterval: time.Hour}
	store, err := newBridgeStateStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(store.path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	ready, done, cancel := startBridgeForTest(t, cfg, nil)
	waitBridgeReady(t, ready, done)
	stopBridgeForTest(t, done, cancel)
	messages := bridgeMessagesForTest(t, root, "codex")
	kept, err := filepath.Glob(store.path + ".*.kept")
	if err != nil || len(kept) != 1 {
		t.Fatalf("kept corrupt state paths = %v, %v", kept, err)
	}
	if len(messages) != 1 || !strings.Contains(messages[0], "bridge_state_reset") || !strings.Contains(messages[0], kept[0]) || !strings.Contains(messages[0], "check for downtime changes") {
		t.Fatalf("corrupt-state messages = %q, kept = %v", messages, kept)
	}
}

func TestBridgeFailedSaveRetainsCatchUpState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not refuse writes on Windows")
	}
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "completion after failed save", "status": TaskStatusInProgress, "assigned_to": "codex"})
	root := t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}
	baselineBridgeForTest(t, cfg)
	store, states, deps, resume, err := openBridgeState(cfg)
	if err != nil || !resume {
		t.Fatalf("load baseline: resume = %v, err = %v", resume, err)
	}
	if err := CompleteTask(t.Name(), "one", "codex", "", map[string]any{"ci_status": "green"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pollForChanges(cfg, states, deps); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(store.path), 0o500); err != nil {
		t.Fatal(err)
	}
	store.saveAfterPoll(true, states, deps)
	if err := os.Chmod(filepath.Dir(store.path), 0o700); err != nil {
		t.Fatal(err)
	}
	if !store.dirty {
		t.Fatal("failed save was not retained for a later retry")
	}
	_, savedStates, _, _, err := openBridgeState(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := savedStates["one"]; got != "in_progress:codex" {
		t.Fatalf("failed save replaced prior state with %q", got)
	}
	resumeBridgeForTest(t, cfg)
	messages := bridgeMessagesForTest(t, root, "codex")
	if len(messages) != 1 || !strings.Contains(messages[0], "task_completed") {
		t.Fatalf("restart after failed save delivered %q, want one completion", messages)
	}
}
