//go:build darwin || linux

package cli

import (
	"os"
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

// A reused wake with legacy Startup semantics still handles guarded markers.
func TestGuardedStartupWithOldReusedWakeKeepsMarker(t *testing.T) {
	h, config, real, markerPath := newCodexProperModeHarness(t)
	writeCodexConfigForTest(t, config, "[projects.\""+real+"\"]\ntrust_level = \"untrusted\"\n")
	fake := fakeCodexForTest(t, t.TempDir(), "0.178.0", emptyCodexHooksForTest(), `{"id":3,"result":{"requirements":null}}`, "")
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error { return nil }
	t.Cleanup(func() { coopExecProcess = oldExec })
	session, root := "", h.root
	c := &coopExecRun{
		managedLaunchNonce: "72727272-7272-4272-8272-727272727272",
		rootFlag:           &root, sessionFlag: &session,
		root: h.root, agentHandle: "codex", binaryPath: fake, cmdName: fake,
		agentArgs: []string{"-c", "check_for_update_on_startup=false"},
		baseEnv:   os.Environ(), wakeOwned: true, wakeReused: true,
		cleanupWakeHelper: func(bool) error { return nil },
	}
	_, _, err := captureEnvOutput(t, c.execAgent)
	if err == nil {
		t.Fatal("fake exec boundary returned success")
	}
	held := readStartupMarkerForTest(t, markerPath)
	if held.Harness != "codex" || held.RolloutEvidence {
		t.Fatalf("guarded Startup marker = %#v", held)
	}
}

func TestManagedStartupWithOldReusedWakeUsesPlainDelivery(t *testing.T) {
	h, _, _, markerPath := newCodexTrustDialogHarness(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	fake := fakeVersionBinaryForTest(t, "pi", "1.8.0")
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
