//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

// Capability comes from the lock record, never a version.
func TestWakeStartupMarkerCapability(t *testing.T) {
	for _, test := range []struct {
		capability string
		want       bool
	}{
		{"", false}, {"dev", false}, {"future-unknown", false}, {wakelock.StartupHoldMarkerV1, true},
	} {
		if got := wakeHasStartupMarkerSemantics(wakelock.Lock{StartupHoldCapability: test.capability}); got != test.want {
			t.Errorf("capability %q = %v, want %v", test.capability, got, test.want)
		}
	}
}

// Clear launches do not restart; refused holds write no marker.
func TestStartupGateRunsOnlyForHoldBeforeMarkerWrite(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	calls := 0
	gate := func() error {
		calls++
		return errors.New("cannot restart exact owner")
	}
	if err := syncStartupDialogMarkerModeGated(h.root, "codex", "/usr/local/bin/claude", nil, false, true, gate); err == nil {
		t.Fatal("unclear startup passed a refused wake gate")
	}
	if calls != 1 {
		t.Fatalf("hold gate calls = %d", calls)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("refused gate wrote Startup marker: %v", err)
	}
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(configDir, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syncStartupDialogMarkerModeGated(h.root, "codex", "/usr/local/bin/claude", nil, false, true, gate); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("clear startup ran the wake gate: calls = %d", calls)
	}
}

// #2733: an old reused wake gets no hold and no restart request.
func TestReusedWakeWithoutMarkerCapabilityDoesNotRestart(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	c := &coopExecRun{root: h.root, agentHandle: "codex", wakeReused: true}
	if err := c.ensureReusedWakeStartupCapability(); err != nil {
		t.Fatalf("old reused wake attempted a capability restart: %v", err)
	}
	if !c.wakeReused || c.wakeMarkerOnly {
		t.Fatalf("old reused wake state = reused %v, marker-only %v", c.wakeReused, c.wakeMarkerOnly)
	}
}

func TestManagedStartupWithOldReusedWakeUsesPlainDelivery(t *testing.T) {
	h, _, _, markerPath := newCodexTrustDialogHarness(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	fake := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return nil }
	t.Cleanup(func() { coopExecProcess = oldExec })
	session, root := "", h.root
	c := &coopExecRun{
		managedLaunchNonce: "72727272-7272-4272-8272-727272727272",
		rootFlag:           &root, sessionFlag: &session,
		root: h.root, agentHandle: "codex", binaryPath: fake, cmdName: fake,
		baseEnv: os.Environ(), wakeOwned: true, wakeReused: true,
		cleanupWakeHelper: func(bool) error { return nil },
	}
	_, stderr, err := captureEnvOutput(t, c.execAgent)
	if err == nil {
		t.Fatal("fake exec boundary returned success")
	}
	if _, statErr := os.Stat(markerPath); !os.IsNotExist(statErr) {
		t.Fatalf("old reused wake received Startup marker: %v", statErr)
	}
	if !strings.Contains(stderr, "dialog guard: plain") {
		t.Fatalf("old reused wake delivery = %q", stderr)
	}
}

// The production wake writer must advertise the marker capability.
func TestNewWakeLockAdvertisesStartupMarkerCapability(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	lock, err := newWakeLock(h.root, "codex", wakeLockAcquireOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if lock.StartupHoldCapability != wakelock.StartupHoldMarkerV1 {
		t.Fatalf("new wake capability = %q", lock.StartupHoldCapability)
	}
}
