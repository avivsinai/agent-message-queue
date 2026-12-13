package swarm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type settleEventRefresher struct {
	bridgeRefresher
	ready         chan struct{}
	completed     <-chan struct{}
	cancel        context.CancelFunc
	completionSet bool
}

func (r *settleEventRefresher) settle() error {
	err := r.bridgeRefresher.settle()
	if r.ready != nil {
		close(r.ready)
		r.ready = nil
	}
	select {
	case <-r.completed:
		// A settle can follow a poll that started before completion. Stop at
		// the next settle so one complete poll has observed the completed task.
		if r.completionSet {
			r.cancel()
		}
		r.completionSet = true
	default:
	}
	return err
}

func TestSwarmUpgradeStateFailureDoesNotStopBridge(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "keep bridge running", "status": TaskStatusInProgress, "assigned_to": "codex"})
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "meta"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, StateDir: root, Version: "1.2.3", UsePoll: true, PollInterval: 5 * time.Millisecond}
	completed := make(chan struct{})
	ready := make(chan struct{})
	refresh := &settleEventRefresher{bridgeRefresher: newBridgeRefresher(cfg), ready: ready, completed: completed, cancel: cancel}
	bridgeDone := make(chan error, 1)
	var bridgeSync sync.WaitGroup
	bridgeSync.Add(1)
	go func() {
		defer bridgeSync.Done()
		bridgeDone <- runBridge(ctx, cfg, refresh)
	}()
	// Join on every failure, including CompleteTask, before TempDir cleanup.
	defer func() {
		cancel()
		bridgeSync.Wait()
	}()
	// This timer bounds failure waits only. Delivery events stop the bridge.
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	select {
	case <-ready:
	case err := <-bridgeDone:
		t.Fatalf("bridge stopped before its first refresh: %v", err)
	case <-timeout.C:
		t.Fatal("bridge did not reach its first refresh within 5s")
	}
	if err := CompleteTask(t.Name(), "one", "codex", "", nil); err != nil {
		t.Fatal(err)
	}
	close(completed)
	select {
	case err := <-bridgeDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runBridge = %v, want stop after delivery despite self-refresh directory refusal", err)
		}
	case <-timeout.C:
		t.Fatal("bridge did not deliver the completed task within 5s")
	}
	entries, err := os.ReadDir(filepath.Join(root, "agents", "codex", "inbox", "new"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("delivered transitions with unavailable refresh state = %d, want reset and completion", len(entries))
	}
	var bodies []string
	for _, entry := range entries {
		body, err := os.ReadFile(filepath.Join(root, "agents", "codex", "inbox", "new", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, string(body))
	}
	joined := strings.Join(bodies, "\n")
	if !strings.Contains(joined, "task_completed") || !strings.Contains(joined, "bridge_state_reset") {
		t.Fatalf("task messages = %q, want state reset and actual completion after startup", joined)
	}
}

func TestSwarmRunBridgeCleansOnlyItsOwnPIDState(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	if err := os.WriteFile(filepath.Join(tasks, "one.json"), []byte(`{"id":"one","title":"test","status":"pending"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	root, stateDir := t.TempDir(), t.TempDir()
	for _, dir := range []string{filepath.Join(root, "meta"), filepath.Join(stateDir, "meta")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, StateDir: stateDir, Version: "1.2.3", UsePoll: true}
	refresh := newBridgeRefresher(cfg)
	driver := refresh.(*bridgeRefreshDriver)
	wantKey := fmt.Sprintf("swarm-bridge.%d", os.Getpid())
	if driver.key != wantKey {
		t.Fatalf("process key = %q, want %q", driver.key, wantKey)
	}
	if key := newBridgeRefresher(BridgeConfig{}).processKey(); key != "" {
		t.Fatal("dev no-op process key =", key)
	}
	if err := RunBridge(ctx, cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunBridge = %v", err)
	}
	base := filepath.Join(stateDir, "meta")
	statePath, lockPath := selfupgrade.StatePaths(base, wantKey)
	if err := os.WriteFile(statePath, []byte("kept for cleanup proof"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, []byte("kept for cleanup proof"), 0o600); err != nil {
		t.Fatal(err)
	}
	foreignPath, _ := selfupgrade.StatePaths(base, "swarm-bridge.1")
	if err := os.WriteFile(foreignPath, []byte("another owner"), 0o600); err != nil {
		t.Fatal(err)
	}
	statePath, lockPath = selfupgrade.StatePaths(filepath.Join(root, "meta"), wantKey)
	cfg.StateDir = ""
	ctx, cancel = context.WithCancel(t.Context())
	cancel()
	if err := RunBridge(ctx, cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("second RunBridge = %v", err)
	}
	for _, path := range []string{statePath, lockPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("stopped driver retained %s: %v", path, err)
		}
	}
	if data, err := os.ReadFile(foreignPath); err != nil || string(data) != "another owner" {
		t.Fatalf("other process record was modified: %q, %v", data, err)
	}
}
