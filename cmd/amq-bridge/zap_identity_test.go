//go:build unix

package main

import (
	"errors"
	"os"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found one-shot identity initialization bypassed pause.
func TestIdentityInitHonorsPause(t *testing.T) {
	root := newBridgeRoot(t, "bob")
	writeHostID(t, root, "alpha")
	if err := zapgate.SlotAdd(root, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	var refusal *zapgate.Refusal
	if err := runIdentityInit([]string{"--root", root}); !errors.As(err, &refusal) {
		t.Errorf("expected gate refusal, got %v", err)
	}
	if _, err := os.Stat(bridge.IdentityPath(root)); !os.IsNotExist(err) {
		t.Errorf("identity changed: %v", err)
	}
}

// Review found that the bridge returned exit 1 on a copied binding.
func TestBridgeCopiedSlotExit(t *testing.T) {
	root := newBridgeRoot(t, "bob")
	if err := zapgate.SlotAdd(root, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	other := newBridgeRoot(t, "bob")
	data, err := os.ReadFile(zapgate.BindingPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zapgate.BindingPath(other), data, 0600); err != nil {
		t.Fatal(err)
	}
	var exit exitError
	err = runRetainedCommand("identity", func() error { h, err := zapgate.Admit(other); h.Release(); return err })
	if !errors.As(err, &exit) || exit.code != 6 {
		t.Fatalf("copied binding: %v", err)
	}
}
