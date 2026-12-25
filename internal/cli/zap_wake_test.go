//go:build darwin || linux

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Review found wake could create a mailbox during pause. Local presence can still refresh.
func TestWakeQueuePause(t *testing.T) {
	for _, op := range []string{"presence", "mailbox"} {
		t.Run(op, func(t *testing.T) {
			root, _ := probeZapRoot(t)
			me := "bob"
			if op == "mailbox" {
				me = "carol"
				if err := os.Mkdir(filepath.Join(root, "agents", me), 0700); err != nil {
					t.Fatal(err)
				}
			}
			agent, err := openExistingWakeAgentDir(root, me)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = agent.Close() }()
			if err := zapgate.Pause(root); err != nil {
				t.Fatal(err)
			}
			if op == "presence" {
				if err := touchWakePresenceInDir(agent, me); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(agent.path, "presence.json")); err != nil {
					t.Fatal(err)
				}
				return
			}
			before := snapshotTreeDigest(t, root)
			err = ensureWakeMailbox(agent)
			if err == nil || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") || before != snapshotTreeDigest(t, root) {
				t.Fatalf("paused wake changed the queue or returned the wrong refusal: %v", err)
			}
			if err := zapgate.Resume(root); err != nil {
				t.Fatal(err)
			}
			if err := ensureWakeMailbox(agent); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(agent.path, "inbox/new")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Review found both seat operations could reach backend changes without admission.
func TestSeatChangesRefusePause(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, _, _ := setupCloseStopSession(t, "collab", "claude", backend)
	base, familyErr := zapgate.FamilyBase(root)
	if familyErr != nil {
		t.Fatal(familyErr)
	}
	if err := zapgate.SlotAdd(base, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	before := snapshotTreeDigest(t, root)
	for _, op := range []string{"replace", "remove"} {
		err := runLaunch([]string{"seat", op, "--root", root, "--handle", "claude", "--stop"})
		if err == nil || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") || backend.closed != 0 || before != snapshotTreeDigest(t, root) {
			t.Errorf("%s closed=%d err=%v", op, backend.closed, err)
		}
	}
}

// Review found startup and re-exec exited on a paused slot.
func TestPausedWakeStartup(t *testing.T) {
	root, _ := probeZapRoot(t)
	agent, err := openExistingWakeAgentDir(root, "bob")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agent.Close() }()
	if err := zapgate.Pause(root); err != nil {
		t.Fatal(err)
	}
	disabled := true
	start := wakeStart{flags: &wakeStartFlags{noSelfUpgrade: &disabled}, me: "bob", root: root, activeAgentDir: agent}
	if err := start.prepareNotifier(); err != nil {
		t.Fatal(err)
	}
}

func setClosedWakeRoot(t *testing.T, root, control, reason string) {
	t.Helper()
	g, _, err := zapgate.Status(root)
	if err != nil {
		t.Fatal(err)
	}
	g.State, g.Reason = zapgate.StateClosed, reason
	g.Generation++
	if err := zapgate.WriteGate(control, g); err != nil {
		t.Fatal(err)
	}
}

func closedWakeRoot(t *testing.T, reason string) string {
	t.Helper()
	root, control := probeZapRoot(t)
	setClosedWakeRoot(t, root, control, reason)
	return root
}

func recoveryWakeRoot(t *testing.T) string {
	t.Helper()
	return closedWakeRoot(t, zapgate.ReasonRecovery)
}

func surrenderedWakeRoot(t *testing.T) string {
	t.Helper()
	return closedWakeRoot(t, zapgate.ReasonSurrendered)
}

// A new wake must not ring for mail that the surrendered queue refuses to drain.
func TestSurrenderedWakeStartupMatchesDrain(t *testing.T) {
	root := surrenderedWakeRoot(t)
	before := snapshotTreeDigest(t, root)
	drainErr := runDrain([]string{"--root", root, "--me", "bob"})
	wakeErr := runWakeWithLoop([]string{"--root", root, "--me", "bob", "--inject-mode", "none", "--interrupt-cmd", "none", "--no-self-upgrade"}, func(wakeConfig) error {
		t.Fatal("wake started on a surrendered queue")
		return nil
	})
	if drainErr == nil || wakeErr == nil || drainErr.Error() != wakeErr.Error() {
		t.Fatalf("drain=%v wake=%v, want the same refusal", drainErr, wakeErr)
	}
	if err := checkWakeRecovery(root); err != nil {
		t.Fatalf("running wake recovery behavior changed: %v", err)
	}
	if before != snapshotTreeDigest(t, root) {
		t.Fatal("surrendered wake startup changed the queue")
	}
}

// Review of agent-message-queue-e4g4: wake check offered a repair as agent_safe
// on a queue that moved away. The repair removed the lock, the gate refused the
// new wake, and the files that stayed blocked each return of the project.
func TestSurrenderedQueueRefusesWakeRepairAndNamesDoctor(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root, control := t.TempDir(), t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "alice,bob"}); err != nil {
		t.Fatal(err)
	}
	target := mustNewWakeTargetForTest(t, root, "bob", writeExecutableForTest(t, "injector"), nil)
	lockPath := writeWakeLockForTest(t, root, "bob", bindWakeLockToTarget(wakeLock{PID: 4242, Executable: "/opt/homebrew/bin/amq"}, target))
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo { return wakeProcessInfo{PID: pid} })
	if err := writeWakeTarget(root, "bob", target); err != nil {
		t.Fatal(err)
	}
	writeWakeRepairFloorForTest(t, root, "bob", target, nil)
	if err := zapgate.SlotAdd(root, control, "e", "i"); err != nil {
		t.Fatal(err)
	}
	setClosedWakeRoot(t, root, control, zapgate.ReasonSurrendered)
	stubStartWakeFromTarget(t, func(string, string, wakeTarget, wakeRepairFloor) (int, error) {
		t.Fatal("repair started a wake on a surrendered queue")
		return 0, nil
	})

	before := snapshotTreeDigest(t, root)
	if result, err := repairWake(root, "bob"); err == nil || !strings.Contains(err.Error(), "ZAP_GATE_CLOSED") || result.Status != "refused" {
		t.Fatalf("repair = %+v, %v", result, err)
	}
	if before != snapshotTreeDigest(t, root) {
		t.Fatal("the refused repair changed the queue")
	}
	doctor := wakeDoctorStaleWakeRemedy(canonicalWakeRoot(root)).String()
	check := renderWakeCheckV1(inspectWakeCheckDecision(root, "bob"))
	if check.CanRepairInjectVia || check.CanStartHere || check.RestartCapability != wakeRestartAgentSafe || !strings.HasSuffix(check.NextAction, doctor) {
		t.Fatalf("check of the crashed wake = %+v", check)
	}

	// Without the lock nothing is left to do here, and a new wake always refuses.
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	check = renderWakeCheckV1(inspectWakeCheckDecision(root, "bob"))
	if check.CanStartHere || check.RestartCapability != wakeRestartUnavailable || !strings.Contains(check.NextAction, "see amq-zap status --root") {
		t.Fatalf("check without a wake = %+v", check)
	}
}

// A reclaimed scratch queue admitted an existing wake mailbox before discharge.
func TestWakeRefusesUndischargedRecovery(t *testing.T) {
	root := recoveryWakeRoot(t)
	before := snapshotTreeDigest(t, root)
	err := runWakeWithLoop([]string{"--root", root, "--me", "bob", "--inject-mode", "none", "--interrupt-cmd", "none", "--no-self-upgrade"}, func(wakeConfig) error { t.Fatal("wake started during recovery"); return nil })
	if err == nil || !strings.Contains(err.Error(), "closed/recovery") || before != snapshotTreeDigest(t, root) {
		t.Fatalf("wake changed queue or returned wrong refusal: %v", err)
	}
}

// Review found the Stop hook requested a turn for mail that cannot drain.
func TestStopIgnoresUndischargedMail(t *testing.T) {
	root := recoveryWakeRoot(t)
	data, err := (format.Message{Header: format.Header{ID: "one", From: "alice", To: []string{"bob"}, Thread: "work/x"}, Body: "unknown"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "agents/bob/inbox/new/one.md"), data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "bob")
	var out bytes.Buffer
	if err := writeCoopStop(strings.NewReader("{}"), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), `"block"`) {
		t.Fatalf("hook requested a turn: %s", out.String())
	}

	// A failed gate read must not silently suppress the only mail notification.
	_, m, err := zapgate.Status(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(m.Control, zapgate.GateName)); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := writeCoopStop(strings.NewReader("{}"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"block"`) {
		t.Fatalf("missing gate silenced hook: %s", out.String())
	}
}
