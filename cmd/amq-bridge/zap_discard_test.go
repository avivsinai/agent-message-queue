//go:build unix

package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found discard could append a fact under a paused bridge.
func TestPauseRefusesBridgeDiscard(t *testing.T) {
	root := newBridgeRoot(t, "bob")
	if err := zapgate.SlotAdd(root, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	args := []string{"--root", root, "--peer", "alpha", "--id", "b" + strings.Repeat("a", 51)}
	var refusal *zapgate.Refusal
	if err := runDiscard(args); !errors.As(err, &refusal) {
		t.Fatalf("expected pause, got %v", err)
	}
	if err := zapgate.Resume(root); err != nil {
		t.Fatal(err)
	}
	if err := runDiscard(args); err != nil {
		t.Fatal(err)
	}
}
