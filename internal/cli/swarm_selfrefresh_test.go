package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/swarm"
)

func TestSwarmBridgeMovesToStoreBeforeStartupReporting(t *testing.T) {
	previousStore := runSwarmFromStore
	previousStart := writeSwarmBridgeStartJSON
	t.Cleanup(func() {
		runSwarmFromStore = previousStore
		writeSwarmBridgeStartJSON = previousStart
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	order := []string{}
	runSwarmFromStore = func(string) error {
		order = append(order, "store")
		cancel()
		return errors.New("test store unavailable")
	}
	writeSwarmBridgeStartJSON = func(swarm.BridgeConfig, bool) error {
		order = append(order, "report")
		return nil
	}
	claude := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	if err := os.MkdirAll(filepath.Join(claude, "tasks", "release"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := executeSwarmBridge(ctx, swarm.BridgeConfig{TeamName: "release", AMQRoot: t.TempDir(), AgentHandle: "codex"}, true); err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 || order[0] != "store" || order[1] != "report" {
		t.Fatalf("entrance order = %v, want store before startup report", order)
	}
}

func TestSwarmBridgeNoSelfUpgradeFlagReachesRunningConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AM_ROOT", root)
	previous := runPreparedSwarmBridge
	t.Cleanup(func() { runPreparedSwarmBridge = previous })
	var captured swarm.BridgeConfig
	runPreparedSwarmBridge = func(_ context.Context, cfg swarm.BridgeConfig, _ bool) error {
		captured = cfg
		return nil
	}
	if err := runSwarmBridge([]string{"--root", root, "--me", "codex", "--agent-id", "external-codex", "--team", "release-team", "--poll", "--no-self-upgrade"}); err != nil {
		t.Fatal(err)
	}
	if !captured.NoSelfUpgrade {
		t.Fatalf("NoSelfUpgrade = false; parsed flag did not reach BridgeConfig: %+v", captured)
	}
	if captured.Version == "" || captured.StateDir != baseRootOf(root) || !captured.UsePoll {
		t.Fatalf("incomplete production bridge config: %+v", captured)
	}
	if _, err := os.Stat(filepath.Join(root, "agents")); !os.IsNotExist(err) {
		t.Fatalf("flag-only run unexpectedly created mailbox state: %v", err)
	}
}
