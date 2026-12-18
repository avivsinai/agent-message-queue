//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

// Owner capability rule: capability comes from the lock record, never a version.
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

// Owner capability rule: clear launches do not restart; refused holds write no marker.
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

// Pre-merge mutant probe: a restart with the old generation passed the gate.
func TestReusedWakeRestartRequiresNewCapableGeneration(t *testing.T) {
	before := wakeLock{Generation: "g1"}
	for _, test := range []struct {
		name  string
		after wakeLock
		want  bool
	}{
		{"same generation", wakeLock{Generation: "g1", StartupHoldCapability: wakelock.StartupHoldMarkerV1}, false},
		{"missing generation", wakeLock{StartupHoldCapability: wakelock.StartupHoldMarkerV1}, false},
		{"unknown capability", wakeLock{Generation: "g2"}, false},
		{"new capable generation", wakeLock{Generation: "g2", StartupHoldCapability: wakelock.StartupHoldMarkerV1}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validateReusedWakeRestart(before, test.after); (err == nil) != test.want {
				t.Fatalf("restart validation = %v, want success %v", err, test.want)
			}
		})
	}
}

// Pre-merge mutant probe: hand-written locks hid the real writer's missing key.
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
