package cli

import "testing"

func TestSwarmBridgeAcceptsNoSelfUpgradeThroughFlagParsing(t *testing.T) {
	if err := runSwarmBridge([]string{"--no-self-upgrade", "--help"}); err != nil {
		t.Fatalf("swarm bridge --no-self-upgrade --help = %v, want help", err)
	}
}
