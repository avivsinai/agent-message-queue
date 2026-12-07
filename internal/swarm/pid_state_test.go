package swarm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func TestSwarmRunBridgeCleansOnlyItsOwnPIDState(t *testing.T) {
	_, tasks := setupTasksDir(t, t.Name())
	if err := os.WriteFile(filepath.Join(tasks, "one.json"), []byte(`{"id":"one","title":"test","status":"pending"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	root, stateDir := t.TempDir(), t.TempDir()
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root, StateDir: stateDir, Version: "1.2.3", UsePoll: true}
	refresh := newBridgeRefresher(cfg)
	driver := refresh.(*bridgeRefreshDriver)
	wantKey := fmt.Sprintf("swarm-bridge.%d", os.Getpid())
	if driver.key != wantKey {
		t.Fatalf("process key = %q, want %q", driver.key, wantKey)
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
