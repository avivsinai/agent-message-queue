package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/swarm"
)

func TestSwarmBridgeNoSelfUpgradeFlagReachesRunningConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AM_ROOT", root)
	home := t.TempDir()
	t.Setenv("HOME", home)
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
