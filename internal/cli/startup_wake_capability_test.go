//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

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

func TestReusedWakeRestartMustProveCapability(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	writeWakeLockForTest(t, h.root, "codex", wakeLock{Generation: "g1"})
	c := &coopExecRun{root: h.root, agentHandle: "codex", wakeReused: true}
	oldRestart := requestCoopWakeRestart
	t.Cleanup(func() { requestCoopWakeRestart = oldRestart })
	requestCoopWakeRestart = func(root, me string) (wakeRestartResult, error) {
		writeWakeLockForTest(t, root, me, wakeLock{Generation: "g2", StartupHoldCapability: wakelock.StartupHoldMarkerV1})
		return wakeRestartResult{Status: "restarted"}, nil
	}
	if err := c.ensureReusedWakeStartupCapability(); err != nil {
		t.Fatal(err)
	}
	if !c.wakeMarkerOnly || c.wakeReused {
		t.Fatalf("capability state = markerOnly %v reused %v", c.wakeMarkerOnly, c.wakeReused)
	}
}

func TestReusedWakeRestartRefusesUnknownCapability(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	writeWakeLockForTest(t, h.root, "codex", wakeLock{Generation: "g1"})
	c := &coopExecRun{root: h.root, agentHandle: "codex", wakeReused: true}
	oldRestart := requestCoopWakeRestart
	t.Cleanup(func() { requestCoopWakeRestart = oldRestart })
	requestCoopWakeRestart = func(root, me string) (wakeRestartResult, error) {
		writeWakeLockForTest(t, root, me, wakeLock{Generation: "g2"})
		return wakeRestartResult{Status: "restarted"}, nil
	}
	if err := c.ensureReusedWakeStartupCapability(); err == nil {
		t.Fatal("missing capability passed the Startup gate")
	}
	requestCoopWakeRestart = func(string, string) (wakeRestartResult, error) {
		return wakeRestartResult{}, errors.New("restart unavailable")
	}
	if err := c.ensureReusedWakeStartupCapability(); err == nil {
		t.Fatal("unavailable restart passed the Startup gate")
	}
}
