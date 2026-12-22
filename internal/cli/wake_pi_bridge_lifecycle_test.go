//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func writePiBridgeLivenessFile(t *testing.T, root, me string, pid int, gen string, rev int, live bool, mod time.Time, processStart ...string) {
	t.Helper()
	dir := filepath.Join(root, "agents", me, "extensions", "pi-bridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := map[string]any{
		"protocol":           wakePiBridgeProtocol,
		"live":               live,
		"at":                 mod.UTC().Format(time.RFC3339Nano),
		"pid":                pid,
		"surface":            "tui",
		"session_generation": gen,
		"bridge_revision":    rev,
		"doorbell":           true,
	}
	if len(processStart) > 0 {
		record["process_start"] = processStart[0]
	}
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bridge.liveness")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

// hgwz.1 field report on 0.181.0: a refusal from a finished cohort made
// freshly filed mail look like it had been held for hours. Replay the copied
// seat's older refusal and later claim with independent cohort hashes.
func TestPiBridgeHoldFollowsNewestAskAndItsUnreadMail(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	const generation = "field-generation"
	writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, generation, 8, true, h.now)
	dir := filepath.Join(fsq.AgentBase(h.root, h.cfg.me), "extensions", "pi-bridge")
	write := func(path string, data []byte, at time.Time) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	record := func(path string, value any, at time.Time) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		write(path, data, at)
	}
	mail := func(id string, at time.Time) {
		t.Helper()
		write(filepath.Join(fsq.AgentInboxNew(h.root, h.cfg.me), id+".md"), []byte("unread message"), at)
	}
	ask := func(ids []string, generation, decision string, at time.Time) {
		t.Helper()
		id := wakePiBridgeAttemptID(ids, at)
		req := wakePiBridgeRequest{
			Protocol: wakePiBridgeProtocol, Op: "doorbell", Attempt: id,
			Generation: generation, PID: 4242,
			Deadline: at.Add(wakePiBridgeDecisionDeadline).UTC().Format(time.RFC3339Nano),
		}
		if err := publishWakePiBridgeRequest(dir, req, nil); err != nil {
			t.Fatal(err)
		}
		base := filepath.Join(dir, "doorbell", id)
		if err := os.Chtimes(base+".json", at, at); err != nil {
			t.Fatal(err)
		}
		record(base+".cohort.json", wakePiBridgeCohort{
			Protocol: wakePiBridgeProtocol, Attempt: id, MessageIDs: ids,
		}, at)
		reason := ""
		if decision == "refused" {
			reason = wakePiBridgeLegacyBusyReason
		}
		record(base+".decision.json", wakePiBridgeDecision{
			Protocol: wakePiBridgeProtocol, Attempt: id, Decision: decision, Reason: reason,
		}, at)
	}

	old := h.now.Add(-350 * time.Minute)
	ask([]string{"repeated"}, generation, "refused", old)
	mail("new-brief", h.now.Add(-18*time.Minute))
	mail("later-brief", h.now.Add(-12*time.Minute))
	if hold := inspectWakePiBridgeHold(h.root, h.cfg.me, h.now); hold != nil {
		t.Errorf("a refusal for other mail reported a hold: %+v", hold)
	}
	ids := []string{"new-brief", "later-brief"}
	claimedAt := h.now.Add(-5 * time.Second)
	ask(ids, generation, "claimed", claimedAt)
	mail("repeated", old.Add(-time.Second))
	if hold := inspectWakePiBridgeHold(h.root, h.cfg.me, h.now); hold != nil {
		t.Errorf("a later claim did not clear the historical refusal: %+v", hold)
	}
	claimed := wakePiBridgeAttemptID(ids, claimedAt)
	h.writeBridgeResult(claimed, true)
	doorbellDir := filepath.Join(dir, "doorbell")
	pruneWakePiBridgeAttempts(doorbellDir, map[string]bool{claimed + ".result.json": true}, nil, nil, h.now)
	if _, err := os.Stat(filepath.Join(doorbellDir, claimed+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("accounted claim was not retired: %v", err)
	}
	if hold := inspectWakePiBridgeHold(h.root, h.cfg.me, h.now); hold != nil {
		t.Errorf("retiring the later claim resurrected the historical refusal: %+v", hold)
	}

	ask(ids, generation, "refused", h.now.Add(-3*time.Second))
	ask([]string{"repeated"}, "previous-generation", "refused", h.now.Add(-time.Second))
	hold := inspectWakePiBridgeHold(h.root, h.cfg.me, h.now)
	if hold == nil || hold.Event != "bridge_busy" || hold.AgeSeconds == nil || *hold.AgeSeconds != 18*60 {
		t.Fatalf("current refusal should hold only its own unread cohort for 18 minutes: %+v", hold)
	}
}

// Review of PR #2035: a startup bridge has a named model-selection hold,
// and a missing heartbeat cannot disguise itself as model readiness.
func TestPiBridgeNotReadyHoldAndStaleHeartbeat(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "startup-generation", 9, true, h.now)
	path := filepath.Join(h.root, "agents", h.cfg.me, "extensions", "pi-bridge", "bridge.liveness")
	var record map[string]any
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &record) != nil {
		t.Fatalf("read liveness: %v", err)
	}
	record["doorbell"] = false
	data, err = json.Marshal(record)
	if err != nil || os.WriteFile(path, data, 0o600) != nil {
		t.Fatalf("write startup liveness: %v", err)
	}
	if err := os.Chtimes(path, h.now, h.now); err != nil {
		t.Fatal(err)
	}
	if got := inspectWakePiBridgeLiveness(h.root, h.cfg.me, h.now); got.State != piBridgeLivenessNotReady {
		t.Fatalf("fresh startup liveness = %+v", got)
	}
	mail := filepath.Join(fsq.AgentInboxNew(h.root, h.cfg.me), "startup.md")
	if err := os.WriteFile(mail, []byte("unread mail"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(mail, h.now, h.now); err != nil {
		t.Fatal(err)
	}
	hold := inspectWakePiBridgeHold(h.root, h.cfg.me, h.now)
	if hold == nil {
		t.Fatal("startup hold is absent")
	}
	if hold.Event != "bridge_not_ready" {
		t.Errorf("startup hold event = %q", hold.Event)
	}
	if hold.Cause != "pi has no active model yet; select a model in pi to release this hold" || !strings.Contains(hold.Release, "Selecting a model in pi") || !strings.Contains(hold.Release, "restarting the seat") || !strings.Contains(hold.Remedy, "Select a model in pi") {
		t.Errorf("startup hold guidance = %+v", hold)
	}
	staleAt := h.now.Add(-wakePiBridgeHeartbeatMaxAge - time.Second)
	if err := os.Chtimes(path, staleAt, staleAt); err != nil {
		t.Fatal(err)
	}
	if got := inspectWakePiBridgeLiveness(h.root, h.cfg.me, h.now); got.State != piBridgeLivenessStale {
		t.Fatalf("stale startup liveness = %+v", got)
	}
}

// z0qe / lead round 1: distinguish two live programs from an owner-proof failure.
// Two live programs can use one handle: a healthy bridge in one process does
// not mean that its mail can reach the wake owner's seat in another process.
func TestPiBridgeOwnerMismatchNamesBothProgramsAndUnreadAge(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	const (
		bridgePID, ownerPID = 1111, 2222
		bootID              = "11111111-1111-1111-1111-111111111111"
	)
	identity, err := json.Marshal(agentidentity.New(h.cfg.me, harness.Pi, "", h.now))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentidentity.Path(h.root, h.cfg.me), identity, 0o600); err != nil {
		t.Fatal(err)
	}
	writePiBridgeLivenessFile(t, h.root, h.cfg.me, bridgePID, "bridge-generation", 13, true, h.now, "1111.000000000")
	owner := &wakeOwner{PID: ownerPID, ProcessStart: "2222.000000000", BootID: bootID, SessionID: 2222}
	target := mustNewWakeTargetForTest(t, h.root, h.cfg.me, os.Args[0], []string{"wake-test"})
	target.Owner = owner
	digest, err := wakeTargetDigest(target)
	if err != nil {
		t.Fatal(err)
	}
	targetData, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wakeTargetPath(h.root, h.cfg.me), targetData, 0o400); err != nil {
		t.Fatal(err)
	}
	lockPath := writeWakeLockForTest(t, h.root, h.cfg.me, wakeLock{
		PID: ownerPID, ProcessStart: "2222.000000000", BootID: bootID,
		WakeMode: wakeOwnerWakeMode, TargetDigest: digest, Generation: "owner-generation",
		OwnerSchema: wakeOwnerLockSchema, Owner: owner,
	})
	if err := os.Chmod(lockPath, wakeOwnerLockFileMode); err != nil {
		t.Fatal(err)
	}
	writeWakeAppliedForTest(t, h.root, wakeSettingsAppliedFile{
		Generation: "owner-generation", Doorbell: wakeChannelTyped,
	})
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		token := fmt.Sprintf("%d.000000000", pid)
		return wakeProcessInfo{PID: pid, Running: true, StartToken: token, BootID: bootID, Executable: "amq"}
	})
	oldest := h.now.Add(-150 * time.Minute)
	for i := 0; i < 2; i++ {
		path := filepath.Join(fsq.AgentInboxNew(h.root, h.cfg.me), fmt.Sprintf("mail-%02d.md", i))
		if err := os.WriteFile(path, []byte("unread"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := h.now.Add(-time.Minute)
		if i == 0 {
			at = oldest
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name             string
		ownerRunning     bool
		cause, remedy    string
		forbiddenWording string
	}{
		{name: "two live programs", ownerRunning: true, cause: "bridge pid 1111, wake owner pid 2222", remedy: "Close one of the two programs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
				token := fmt.Sprintf("%d.000000000", pid)
				return wakeProcessInfo{PID: pid, Running: pid != ownerPID || tc.ownerRunning, StartToken: token, BootID: bootID, Executable: "amq"}
			})
			insp := inspectWakeHolds(h.root, h.cfg.me, h.now, recipientHoldView)
			if insp.delivery == nil {
				t.Fatal("owner mismatch produced no delivery hold")
			}
			hold := insp.delivery
			if hold.Event != "bridge_owner_mismatch" || hold.AgeSeconds == nil || *hold.AgeSeconds != 9000 ||
				!strings.Contains(hold.Cause, tc.cause) || !strings.Contains(hold.Remedy, tc.remedy) ||
				tc.forbiddenWording != "" && strings.Contains(hold.Cause+hold.Release+hold.Remedy, tc.forbiddenWording) {
				t.Fatalf("owner mismatch hold = %+v", hold)
			}
			_, warning := inspectWakeHolds(h.root, h.cfg.me, h.now, senderHoldView).senderText(h.cfg.me)
			if !strings.Contains(warning, tc.cause) || strings.Contains(warning, "does not answer") {
				t.Fatalf("sender warning = %q", warning)
			}
			out, err := captureStdout(t, func() error {
				return writeWakeCheckText(wakeCheckResult{Agent: h.cfg.me, HealthStatus: wakeHealthHealthy, DeliveryHold: hold})
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{"Notification loop: healthy", tc.cause, tc.remedy} {
				if !strings.Contains(out, text) {
					t.Fatalf("wake check lacks %q:\n%s", text, out)
				}
			}
			delivery := inspectOpsPiBridgeDelivery(h.root, h.cfg.me, h.now)
			if delivery == nil || delivery.State != "held" || delivery.AgeSeconds == nil || *delivery.AgeSeconds != 9000 ||
				!strings.Contains(delivery.Summary, tc.cause) || !strings.Contains(delivery.Summary, tc.remedy) {
				t.Fatalf("doctor delivery = %+v", delivery)
			}
		})
	}
	text := piBridgeHoldTextFor(h.cfg.me, "owner_proof_failed", "", piBridgeFacts{
		Liveness: wakePiBridgeLiveness{PID: bridgePID}, ProcessStatus: piBridgeProcessAlive,
		OwnerProofErr: fmt.Errorf("wake owner pid %d is not running", ownerPID),
	}, owner, false)
	if text.cause != "wake owner pid 2222 is not running" ||
		text.remedy != "Inspect both process identities with: amq wake check --me codex --json" ||
		strings.Contains(text.cause+text.release+text.remedy, "two programs") {
		t.Fatalf("ended-owner text = %+v", text)
	}

}

// Review of the unsynced liveness write: power loss can leave bridge.liveness
// empty, and a seat that restarted as another harness was held for good.
func TestStaleUnreadableLivenessGivesNoBridgeHold(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	dir := filepath.Join(h.root, "agents", h.cfg.me, "extensions", "pi-bridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "bridge.liveness")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := h.now.Add(-wakePiBridgeOwnerStale - time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if got := decidePiBridge(readPiBridgeFacts(h.root, h.cfg.me, false, "", nil, nil, nil, h.now)); got.action != piBridgeActionNotApplicable {
		t.Fatalf("stale empty liveness = %+v, want no bridge hold", got)
	}
	if err := os.Chtimes(path, h.now, h.now); err != nil {
		t.Fatal(err)
	}
	if got := decidePiBridge(readPiBridgeFacts(h.root, h.cfg.me, false, "", nil, nil, nil, h.now)); got.action != piBridgeActionUncertainHold || got.branch != "bridge_unreadable" {
		t.Fatalf("fresh empty liveness = %+v, want the bridge_unreadable hold", got)
	}
}

// hgwz (R1): a live pi bridge is never typed into while busy. A rev-9 bridge
// claims and queues while busy; an older rev-7/8 bridge that refuses busy still
// holds (never falls back to terminal typing past input_max_hold).
func TestBusyBridgeNeverFallsBackToTerminalTyping(t *testing.T) {
	t.Run("rev9 busy bridge claims once and holds second cohort", func(t *testing.T) {
		h := newWakePiBridgeHarness(t)
		h.cfg.harness = harness.Pi
		h.cfg.piBridgeLivenessRead = nil // read real bridge.liveness from disk
		writePiBridgeLivenessFile(t, h.root, "codex", 4242, "gen-1", 9, true, h.now)
		h.capableBridge()
		h.cfg.settings.inputMaxHold = 5 * time.Second
		h.bridgeDecision = "claimed"
		h.deliverPending()

		h.deliver() // publish ask A
		reqs := h.publishedRequests()
		if len(reqs) != 1 {
			t.Fatalf("published requests = %v, want 1", reqs)
		}
		raw, err := os.ReadFile(filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell", reqs[0]))
		if err != nil {
			t.Fatal(err)
		}
		var req map[string]any
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		if got, _ := req["bridge_revision"].(float64); int(got) != 9 {
			t.Fatalf("request bridge_revision = %v, want 9", req["bridge_revision"])
		}
		h.respond() // bridge claims while busy (queues followUp)
		h.deliver() // presented
		if got := h.typedChunks(); len(got) != 0 {
			t.Fatalf("claimed busy bridge typed into terminal: %q", got)
		}

		// Second cohort arrives while first is still queued; bridge refuses
		// "doorbell already queued", wake holds quietly well past input_max_hold
		// with zero terminal writes and no false R2 uncertain-bridge hold.
		h.pending = wakeDoorbellTestFiles(h.t, "pending.md", "second.md")
		h.cfg.cohortIDs = []string{"m1", "m2"}
		h.bridgeDecision = "refused"
		h.bridgeReason = "doorbell already queued"
		for i := 0; i < 5; i++ {
			h.advance(3 * time.Second)
			writePiBridgeLivenessFile(t, h.root, "codex", 4242, "gen-1", 9, true, h.now)
			h.deliver()
			h.respond()
		}
		if got := h.typedChunks(); len(got) != 0 {
			t.Fatalf("busy rev-9 bridge typed into terminal: %q", got)
		}
		if h.cfg.piBridgeHoldActive {
			t.Fatal("healthy rev-9 queued doorbell entered an uncertain-bridge hold")
		}
	})

	t.Run("harness other with live bridge is never typed into", func(t *testing.T) {
		// Correction 2: a renamed pi build can run its wake with --harness other
		// and --inject-mode paste. Recognition keys on the bridge, not --harness.
		h := newWakePiBridgeHarness(t)
		h.cfg.harness = harness.Other
		h.cfg.piBridgeLivenessRead = nil
		writePiBridgeLivenessFile(t, h.root, "codex", 4242, "gen-1", 9, true, h.now)
		h.capableBridge()
		h.cfg.settings.inputMaxHold = 5 * time.Second
		h.bridgeDecision = "refused"
		h.deliverPending()

		for i := 0; i < 5; i++ {
			writePiBridgeLivenessFile(t, h.root, "codex", 4242, "gen-1", 9, true, h.now)
			h.deliver()
			h.respond()
			h.advance(3 * time.Second)
		}
		// Heartbeat goes stale while pi is alive: still held, zero writes.
		h.advance(10 * time.Second)
		h.deliver()
		if got := h.typedChunks(); len(got) != 0 {
			t.Fatalf("--harness other with live/stale bridge typed into terminal: %q", got)
		}
	})

	t.Run("older bridge busy refusal holds past input_max_hold with zero writes", func(t *testing.T) {
		h := newWakePiBridgeHarness(t)
		h.cfg.harness = harness.Pi
		h.cfg.piBridgeLivenessRead = nil
		writePiBridgeLivenessFile(t, h.root, "codex", 4242, "gen-1", 8, true, h.now)
		h.capableBridge()
		h.cfg.settings.inputMaxHold = 5 * time.Second
		h.bridgeDecision = "refused"
		h.deliverPending()

		for i := 0; i < 6; i++ {
			writePiBridgeLivenessFile(t, h.root, "codex", 4242, "gen-1", 8, true, h.now)
			h.deliver()
			h.respond()
			h.advance(3 * time.Second)
		}
		if got := h.typedChunks(); len(got) != 0 {
			t.Fatalf("live bridge busy refusal fell back to terminal typing: %q", got)
		}
	})
}

// hgwz (R2, F3): when bridge state becomes uncertain while the pi process is
// alive (stale heartbeat, missing owner proof, or withdrawn ask), the wake
// holds with zero terminal writes and exposes the hold through inspectWakeHolds
// (senders past the bound, wake check, and desktop notice).
func TestUncertainBridgeWithLivePiHoldsAndNamesHold(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.cfg.me = "pi"
	if err := fsq.EnsureAgentDirs(h.root, "pi"); err != nil {
		t.Fatal(err)
	}
	if err := runInit([]string{"--root", h.root, "--agents", "alice,pi"}); err != nil {
		t.Fatal(err)
	}
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.cfg.settings.heldNotice = true
	var notices []string
	h.cfg.desktopNotify = func(_, body string) error {
		notices = append(notices, body)
		return nil
	}

	// First establish a live bridge for this seat on disk, with a real unread
	// message in inbox/new, then let the heartbeat go stale while pi is alive (F3).
	h.cfg.piBridgeLivenessRead = nil
	writePiBridgeLivenessFile(t, h.root, "pi", 4242, "gen-1", 9, true, h.now)
	msgPath := filepath.Join(fsq.AgentInboxNew(h.root, "pi"), "m1.md")
	if err := os.WriteFile(msgPath, []byte("unread mail"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(msgPath, h.now, h.now); err != nil {
		t.Fatal(err)
	}
	h.deliverPending()
	h.deliver() // publishes ask -> bridge was live
	// Heartbeat ages past wakePiBridgeHeartbeatMaxAge (5s) while pi stays alive.
	h.advance(3 * time.Second)
	h.deliver() // deadline expires -> withdrawn while pi alive -> R2 hold
	h.advance(5 * time.Second)
	h.deliver() // next tick: no pending ask, stale heartbeat, pi still alive -> STILL R2 hold (F3!)

	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("F3 regression: uncertain bridge with live pi typed into terminal: %q", got)
	}

	// Live wake lock so inspectWakeHolds derives the hold purely from on-disk
	// state (bridge.liveness, doorbell/*, inbox/new, .wake.lock) with no extra file.
	writeWakeLockForTest(t, h.root, "pi", wakeLock{
		PID:          4242,
		TTY:          "/dev/ttys005",
		Started:      h.now.UTC().Format(time.RFC3339),
		ProcessStart: "12345",
		BootID:       "11111111-1111-1111-1111-111111111111",
		Executable:   "amq",
		WakeMode:     wakeInjectModePaste,
		Generation:   "pi-gen",
	})
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{
			PID:        pid,
			Running:    true,
			StartToken: "12345",
			BootID:     "11111111-1111-1111-1111-111111111111",
			Executable: "amq",
		}
	})

	// inspectWakeHolds (the one hold inspection of PR 1699) must name the hold
	// for wake check and for senders past the 10m bound.
	later := h.now.Add(12 * time.Minute)
	insp := inspectWakeHolds(h.root, "pi", later, recipientHoldView)
	if insp.delivery == nil {
		t.Fatal("inspectWakeHolds returned nil delivery hold for uncertain pi bridge")
	}
	const wantCause = "the pi bridge does not answer; mail waits until its turn ends or the seat restarts"
	if !strings.Contains(insp.delivery.Cause, wantCause) {
		t.Fatalf("delivery hold cause = %q, want %q", insp.delivery.Cause, wantCause)
	}
	if !strings.Contains(insp.delivery.Remedy, "amq drain --me pi --for-turn") {
		t.Fatalf("delivery hold remedy = %q, want amq drain --me pi --for-turn", insp.delivery.Remedy)
	}
	_, senderWarn := inspectWakeHolds(h.root, "pi", later, senderHoldView).senderText("pi")
	if !strings.Contains(senderWarn, wantCause) {
		t.Fatalf("sender warning past bound = %q, want %q", senderWarn, wantCause)
	}
	if len(notices) == 0 || !strings.Contains(notices[0], wantCause) {
		t.Fatalf("desktop notices = %q, want cause %q", notices, wantCause)
	}

	// Verify amq wake check --json exposes the same delivery_hold (derived
	// against real time.Now() with bridge.liveness stale in the past).
	stale := time.Now().Add(-12 * time.Minute)
	writePiBridgeLivenessFile(t, h.root, "pi", 4242, "gen-1", 9, true, stale)
	if err := os.Chtimes(msgPath, stale, stale); err != nil {
		t.Fatal(err)
	}
	checkOut, err := captureStdout(t, func() error {
		return runWakeCheck([]string{"--root", h.root, "--me", "pi", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var check struct {
		Hold struct {
			Kind   string `json:"kind"`
			Cause  string `json:"cause"`
			Remedy string `json:"remedy"`
		} `json:"delivery_hold"`
	}
	if err := json.Unmarshal([]byte(checkOut), &check); err != nil {
		t.Fatal(err)
	}
	if check.Hold.Kind != "pi_bridge" || !strings.Contains(check.Hold.Cause, wantCause) || !strings.Contains(check.Hold.Remedy, "amq drain --me pi --for-turn") {
		t.Fatalf("wake check delivery_hold = %+v", check.Hold)
	}

	// Once inbox drains (inbox/new becomes empty), the derived R2 hold clears
	// automatically with no separate state file to clean up.
	if err := os.Remove(msgPath); err != nil {
		t.Fatal(err)
	}
	h.deliverEmpty()
	if insp := inspectWakeHolds(h.root, "pi", time.Now(), recipientHoldView); insp.delivery != nil {
		t.Fatalf("hold did not clear after inbox emptied: %+v", insp.delivery)
	}

	// Owner proof failure while bridge is fresh must also hold with zero writes.
	h2 := newWakePiBridgeHarness(t)
	h2.cfg.harness = harness.Pi
	h2.capableBridge()
	h2.proofErr = errors.New("owner proof missing")
	h2.deliverPending()
	h2.deliver()
	if got := h2.typedChunks(); len(got) != 0 {
		t.Fatalf("missing owner proof typed into terminal: %q", got)
	}
}

// hgwz (R3, F2): on a pi-family seat with no bridge loaded, the terminal path
// writes text + Enter ONCE per cohort and never repeats the same unread cohort
// while the turn that may hold it runs.
func TestPiTerminalPathWritesOncePerCohortWithReason(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.cfg.retryUntil = wakeRetryUntilDrained // default drained ladder!
	h.live = nil                             // no bridge loaded

	h.deliverPending()
	stderr := captureWakeStderr(t, func() {
		pending := wakePendingMessages{eligible: h.pendingFiles(), physical: h.pendingFiles()}
		if err := deliverWithNotificationLedger(h.cfg, h.cfg.cohortIDs, peerWakeNotification("waiting mail"), false, pending); err != nil {
			t.Fatal(err)
		}
	})
	if !h.fullLineTyped() {
		t.Fatalf("no-bridge pi seat did not write full doorbell + submit: %q", h.typedChunks())
	}
	if !strings.Contains(stderr, "no_bridge") {
		t.Fatalf("wake log missing bridge-bypass reason: %q", stderr)
	}

	// Verify attempt ledger carries the bypass reason (R4).
	details := h.ledgerDetailsFor("m1")
	foundDetail := false
	for _, d := range details {
		if strings.Contains(d, "branch=no_bridge") &&
			strings.Contains(d, "heartbeat_age=") &&
			strings.Contains(d, "owner_proof=") {
			foundDetail = true
			break
		}
	}
	if !foundDetail {
		t.Fatalf("attempt ledger missing pi-bridge bypass detail (branch/heartbeat_age/owner_proof): %q", details)
	}

	// F2 regression: advance across retry intervals with the same cohort still
	// unread — MUST NOT type a second time.
	for _, step := range []time.Duration{6 * time.Second, 15 * time.Second, 30 * time.Second, 2 * time.Minute} {
		h.advance(step)
		h.deliver()
	}
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("F2 regression: pi terminal path repeated same cohort: %q", got)
	}
}

// Bead hgwz, review round 1 Finding 1 (R6, R8, R9): ONE process-liveness
// predicate decides whether pi exited. With the bridge's named process alive,
// missing/mismatched owner proof, a withdrawn ask, and a clean bridge shutdown
// inside the heartbeat bound hold (never pi_exited). Clean shutdown past the
// heartbeat bound takes the terminal path once per cohort as bridge_unloaded.
func TestDecisionProcessAlivePredicateAndShutdownBound(t *testing.T) {
	liveRec := wakePiBridgeLiveness{PID: 4242, Generation: "g1", Surface: "tui", Doorbell: true, BridgeRevision: 9, State: piBridgeLivenessLive}
	cases := []struct {
		name       string
		facts      piBridgeFacts
		wantAction piBridgeAction
		wantBranch string
	}{
		{
			name: "owner record with failed proof holds",
			facts: piBridgeFacts{
				OwnerBound:    true,
				Liveness:      liveRec,
				ProcessStatus: piBridgeProcessAlive,
				OwnerProofErr: errors.New("owner start identity unavailable"),
			},
			wantAction: piBridgeActionUncertainHold,
			wantBranch: "owner_proof_failed",
		},
		{
			name: "withdrawn ask with live process holds even with running turn",
			facts: piBridgeFacts{
				Liveness:      liveRec,
				CohortAsk:     &piBridgeAskSnapshot{AttemptID: "doorbell-a", Req: wakePiBridgeRequest{PID: 4242, Generation: "g1"}, Decision: "withdrawn", DecisionExists: true},
				ProcessStatus: piBridgeProcessAlive,
				RunningTurn:   true,
			},
			wantAction: piBridgeActionUncertainHold,
			wantBranch: "ask_withdrawn_pi_alive",
		},
		{
			name: "clean shutdown with alive process holds inside heartbeat bound",
			facts: piBridgeFacts{
				Liveness:      wakePiBridgeLiveness{PID: 4242, Generation: "g1", State: piBridgeLivenessShutdown, Age: wakePiBridgeHeartbeatMaxAge},
				ProcessStatus: piBridgeProcessAlive,
			},
			wantAction: piBridgeActionUncertainHold,
			wantBranch: "bridge_shutdown",
		},
		{
			name: "clean shutdown with alive process takes terminal bridge_unloaded past bound",
			facts: piBridgeFacts{
				Liveness:      wakePiBridgeLiveness{PID: 4242, Generation: "g1", State: piBridgeLivenessShutdown, Age: wakePiBridgeHeartbeatMaxAge + time.Second},
				ProcessStatus: piBridgeProcessAlive,
			},
			wantAction: piBridgeActionTerminalAllowed,
			wantBranch: "bridge_unloaded",
		},
		{
			name: "exited process on pi seat logs pi_exited",
			facts: piBridgeFacts{
				SeatIsPi:      true,
				Liveness:      wakePiBridgeLiveness{PID: 4242, Generation: "g1", State: piBridgeLivenessShutdown, Age: time.Second},
				ProcessStatus: piBridgeProcessExited,
			},
			wantAction: piBridgeActionTerminalAllowed,
			wantBranch: "pi_exited",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decidePiBridge(tc.facts)
			if got.action != tc.wantAction || got.branch != tc.wantBranch {
				t.Fatalf("decidePiBridge = (%v, %q), want (%v, %q)", got.action, got.branch, tc.wantAction, tc.wantBranch)
			}
		})
	}
}

// Bead hgwz, review round 1 Finding 2 (R7): a bridge record whose named
// process is not running is history; non-pi harnesses return NotApplicable and
// type normally as on main, while a pi-named seat falls back with pi_exited.
func TestDecisionExitedBridgeIsHistoryForOtherHarnesses(t *testing.T) {
	cases := []struct {
		name       string
		facts      piBridgeFacts
		wantAction piBridgeAction
		wantBranch string
	}{
		{
			name: "non-pi seat ignores exited shutdown bridge record",
			facts: piBridgeFacts{
				SeatIsPi:      false,
				Liveness:      wakePiBridgeLiveness{PID: 4243, Generation: "prior", State: piBridgeLivenessShutdown, Age: time.Hour},
				ProcessStatus: piBridgeProcessExited,
			},
			wantAction: piBridgeActionNotApplicable,
		},
		{
			name: "non-pi seat ignores exited stale bridge record",
			facts: piBridgeFacts{
				SeatIsPi:      false,
				Liveness:      wakePiBridgeLiveness{PID: 4243, Generation: "prior", State: piBridgeLivenessStale, Age: time.Hour},
				ProcessStatus: piBridgeProcessExited,
			},
			wantAction: piBridgeActionNotApplicable,
		},
		{
			name: "non-pi seat ignores exited withdrawn ask",
			facts: piBridgeFacts{
				SeatIsPi:      false,
				Liveness:      wakePiBridgeLiveness{State: piBridgeLivenessAbsent},
				CohortAsk:     &piBridgeAskSnapshot{AttemptID: "doorbell-a", Req: wakePiBridgeRequest{PID: 4243}, Decision: "withdrawn", DecisionExists: true},
				ProcessStatus: piBridgeProcessExited,
			},
			wantAction: piBridgeActionNotApplicable,
		},
		{
			name: "pi seat with exited bridge takes pi_exited terminal path",
			facts: piBridgeFacts{
				SeatIsPi:      true,
				Liveness:      wakePiBridgeLiveness{PID: 4243, Generation: "prior", State: piBridgeLivenessShutdown, Age: time.Hour},
				ProcessStatus: piBridgeProcessExited,
			},
			wantAction: piBridgeActionTerminalAllowed,
			wantBranch: "pi_exited",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decidePiBridge(tc.facts)
			if got.action != tc.wantAction || got.branch != tc.wantBranch {
				t.Fatalf("decidePiBridge = (%v, %q), want (%v, %q)", got.action, got.branch, tc.wantAction, tc.wantBranch)
			}
		})
	}
}

// Bead hgwz, review round 1 Finding 3 (R10): when bridge.liveness vanishes
// while the process named in the ask file is still alive, both the wake and
// inspectWakeHolds call decidePiBridge over the same on-disk facts and report
// the same hold.
func TestDecisionLostHeartbeatRemainsVisibleToInspection(t *testing.T) {
	cases := []struct {
		name       string
		facts      piBridgeFacts
		wantAction piBridgeAction
		wantBranch string
	}{
		{
			name: "absent heartbeat with withdrawn ask of alive process holds",
			facts: piBridgeFacts{
				Liveness:      wakePiBridgeLiveness{State: piBridgeLivenessAbsent},
				CohortAsk:     &piBridgeAskSnapshot{AttemptID: "doorbell-a", Req: wakePiBridgeRequest{PID: 4242, Generation: "g1"}, Decision: "withdrawn", DecisionExists: true},
				ProcessStatus: piBridgeProcessAlive,
			},
			wantAction: piBridgeActionUncertainHold,
			wantBranch: "ask_withdrawn_pi_alive",
		},
		{
			name: "absent heartbeat with alive process from prior cohort ask holds",
			facts: piBridgeFacts{
				Liveness:      wakePiBridgeLiveness{State: piBridgeLivenessAbsent},
				AnyAsk:        &piBridgeAskSnapshot{AttemptID: "doorbell-old", Req: wakePiBridgeRequest{PID: 4242, Generation: "g1"}},
				ProcessStatus: piBridgeProcessAlive,
			},
			wantAction: piBridgeActionUncertainHold,
			wantBranch: "bridge_absent",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decidePiBridge(tc.facts)
			if got.action != tc.wantAction || got.branch != tc.wantBranch {
				t.Fatalf("decidePiBridge = (%v, %q), want (%v, %q)", got.action, got.branch, tc.wantAction, tc.wantBranch)
			}
		})
	}
}

// Bead hgwz, review round 1 Finding 4 (R11): a claim belongs to one process
// identity and one generation. A verified live heartbeat with a newer
// generation supersedes an older claim at once; same-generation claims stay
// protected and unverified heartbeats never supersede.
func TestDecisionNewerGenerationSupersedesClaim(t *testing.T) {
	claim := &piBridgeAskSnapshot{
		AttemptID:      "doorbell-a",
		Req:            wakePiBridgeRequest{PID: 4242, Generation: "gen-1"},
		Decision:       "claimed",
		DecisionExists: true,
	}
	cases := []struct {
		name       string
		facts      piBridgeFacts
		wantAction piBridgeAction
	}{
		{
			name: "same generation stays protected",
			facts: piBridgeFacts{
				Liveness:      wakePiBridgeLiveness{PID: 4242, Generation: "gen-1", Surface: "tui", Doorbell: true, State: piBridgeLivenessLive},
				CohortAsk:     claim,
				ProcessStatus: piBridgeProcessAlive,
			},
			wantAction: piBridgeActionPresentClaim,
		},
		{
			name: "verified newer generation supersedes claim at once",
			facts: piBridgeFacts{
				Liveness:      wakePiBridgeLiveness{PID: 4242, Generation: "gen-2", Surface: "tui", Doorbell: true, State: piBridgeLivenessLive},
				CohortAsk:     claim,
				ProcessStatus: piBridgeProcessAlive,
			},
			wantAction: piBridgeActionSupersedeClaim,
		},
		{
			name: "unverified newer generation does not supersede claim",
			facts: piBridgeFacts{
				OwnerBound:    true,
				Liveness:      wakePiBridgeLiveness{PID: 4242, Generation: "gen-2", Surface: "tui", Doorbell: true, State: piBridgeLivenessLive},
				CohortAsk:     claim,
				ProcessStatus: piBridgeProcessAlive,
				OwnerProofErr: errors.New("owner mismatch"),
			},
			wantAction: piBridgeActionUncertainHold,
		},
		{
			name: "verified replacement pid supersedes claim at once",
			facts: piBridgeFacts{
				Liveness:      wakePiBridgeLiveness{PID: 4244, Generation: "gen-1", Surface: "tui", Doorbell: true, State: piBridgeLivenessLive},
				CohortAsk:     claim,
				ProcessStatus: piBridgeProcessAlive,
			},
			wantAction: piBridgeActionSupersedeClaim,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decidePiBridge(tc.facts)
			if got.action != tc.wantAction {
				t.Fatalf("decidePiBridge = %v, want %v", got.action, tc.wantAction)
			}
		})
	}
}

// hgwz review finding: an ownerless wake held mail even though a live
// bridge served its mailbox.
func TestOwnerlessWakeAsksItsMailboxBridge(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "gen-1", 9, true, h.now)
	facts := readPiBridgeFacts(h.root, h.cfg.me, false, "", nil, nil, nil, h.now)
	if got := decidePiBridge(facts); got.action != piBridgeActionPublishAsk || got.branch != "bridge_by_mailbox" {
		t.Fatalf("ownerless live bridge = %+v, want publication by mailbox", got)
	}
}

// hgwz review finding: a live heartbeat could be mistaken for a dead process
// after inheriting the start identity of an older ask at the same PID.
func TestHeartbeatOwnsProcessIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		want        piBridgeAction
	}{
		{"no start token", "", piBridgeActionUncertainHold},
		{"matching start token", "4242.000000000", piBridgeActionUncertainHold},
		{"different start token", "old-process", piBridgeActionTerminalAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakePiBridgeHarness(t)
			dir := filepath.Join(h.root, "agents", h.cfg.me, "extensions", "pi-bridge")
			doorbell := filepath.Join(dir, "doorbell")
			if err := os.MkdirAll(doorbell, 0o700); err != nil {
				t.Fatal(err)
			}
			ids := []string{"m1"}
			previous := wakePiBridgeRequest{Protocol: wakePiBridgeProtocol, Op: "doorbell", PID: 4242,
				Generation: "old-generation", ProcessStart: "old-process", Attempt: wakePiBridgeAttemptID(ids, h.now)}
			if err := publishWakePiBridgeRequest(dir, previous, nil); err != nil {
				t.Fatal(err)
			}
			if created, err := writeWakePiBridgeWithdrawn(dir, previous.Attempt); err != nil || !created {
				t.Fatalf("withdraw old ask: created=%t err=%v", created, err)
			}
			var token []string
			if tc.token != "" {
				token = []string{tc.token}
			}
			writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "new-generation", 9, true, h.now, token...)
			owner := &wakeOwner{PID: 4243}
			facts := readPiBridgeFacts(h.root, h.cfg.me, true, wakePiBridgeAttemptPrefix(ids), nil, owner, nil, h.now)
			if got := decidePiBridge(facts); got.action != tc.want {
				t.Fatalf("terminal decision = %+v, want action %d", got, tc.want)
			}
		})
	}
}

// hgwz review finding: a PID can be reused between the bridge and owner
// observations, allowing each record to match a different process.
func TestPiBridgeDoesNotAcceptReusedPIDAsOwner(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.cfg.piBridgeLivenessRead = nil
	h.cfg.piBridgeOwnerProof = nil
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	owner := &wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID}
	h.cfg.wakeOwner = owner
	const bridgeStart = "4241.000000000"
	writePiBridgeLivenessFile(t, h.root, h.cfg.me, owner.PID, "gen-1", 9, true, h.now, bridgeStart)

	currentStart := bridgeStart
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		info := wakeProcessInfo{PID: pid, Running: true, StartToken: currentStart, BootID: owner.BootID}
		currentStart = owner.ProcessStart
		return info
	})

	h.deliverPending()
	h.deliver()
	if asks, chunks := h.publishedRequests(), h.typedChunks(); len(asks) != 0 || len(chunks) != 0 {
		t.Fatalf("conflicting start tokens allowed bridge asks %v or terminal writes %q", asks, chunks)
	}
}

// hgwz review finding: a bridge can reload after a terminal bypass is
// selected and before that attempt writes its next chunk.
func TestReloadIsCheckedAtEachTerminalWrite(t *testing.T) {
	for _, chunksBeforeReload := range []int{0, 1} {
		h := newWakePiBridgeHarness(t)
		h.cfg.harness = harness.Pi
		h.cfg.piBridgeLivenessRead = nil
		h.cfg.piBridgeOwnerProof = nil
		writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "unloaded", 9, false, h.now.Add(-10*time.Second))
		reload := func() {
			writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "new-generation", 9, true, h.now)
		}
		if chunksBeforeReload == 0 {
			h.cfg.onNotificationAttemptStart = reload
		} else {
			h.cfg.terminalWrite = checkedTerminalWriter(func(text string) error {
				h.injected = append(h.injected, text)
				if len(h.injected) == chunksBeforeReload {
					reload()
				}
				return nil
			})
		}
		h.deliverPending()
		pending := wakePendingMessages{eligible: h.pendingFiles(), physical: h.pendingFiles()}
		if err := deliverWithNotificationLedger(h.cfg, h.cfg.cohortIDs, peerWakeNotification("mail"), false, pending); err != nil {
			t.Fatal(err)
		}
		if got := len(h.typedChunks()); got != chunksBeforeReload {
			t.Errorf("reload after %d chunks let %d chunks through", chunksBeforeReload, got)
		}
	}
}

// hgwz review finding: a claimed ask with an old heartbeat looked uncertain
// to inspection before the wake reached its separate in-memory deadline.
func TestStaleClaimHoldUsesHeartbeatAge(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.cfg.piBridgeLivenessRead = nil
	h.now = time.Now()
	clearSendMailboxTestEnv(t)
	if err := runInit([]string{"--root", h.root, "--agents", "peer,codex"}); err != nil {
		t.Fatal(err)
	}
	if err := runSend([]string{"--root", h.root, "--me", "peer", "--to", "codex", "--kind", "todo", "--subject", "Fixture", "--body", "Fixture"}); err != nil {
		t.Fatal(err)
	}
	h.capableBridge()
	h.bridgeDecision = "claimed"
	writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "same", 9, true, h.now)
	h.deliverPending()
	h.presentViaBridge()
	if asks := h.publishedRequests(); len(asks) != 1 {
		t.Fatalf("expected one claimed bridge ask before staleness, got %v", asks)
	}
	h.advance(12 * time.Second)
	h.deliver()
	seen := inspectWakeHolds(h.root, h.cfg.me, h.now, recipientHoldView).delivery != nil
	if !h.cfg.piBridgeHoldActive || !seen {
		t.Fatalf("delivery hold=%t and inspection hold=%t; want both", h.cfg.piBridgeHoldActive, seen)
	}
}

func TestPiBridgePositiveDeliveryInspection(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.cfg.me = "pi"
	if err := fsq.EnsureAgentDirs(h.root, "pi"); err != nil {
		t.Fatal(err)
	}
	if err := runInit([]string{"--root", h.root, "--agents", "alice,pi"}); err != nil {
		t.Fatal(err)
	}
	h.now = time.Now().UTC().Truncate(time.Second)
	dir := filepath.Join(h.root, "agents", "pi", "extensions", "pi-bridge")
	doorbellDir := filepath.Join(dir, "doorbell")
	if err := os.MkdirAll(doorbellDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{
			PID:        pid,
			Running:    pid == 4242,
			StartToken: "4242.000000000",
			BootID:     "11111111-1111-1111-1111-111111111111",
			Executable: "amq",
		}
	})
	writeWakeLockForTest(t, h.root, "pi", wakeLock{
		PID:          4242,
		TTY:          "/dev/ttys001",
		Started:      h.now.Format(time.RFC3339),
		ProcessStart: "4242.000000000",
		BootID:       "11111111-1111-1111-1111-111111111111",
		Executable:   "amq",
		WakeMode:     wakeInjectModePaste,
		Generation:   "pi-gen",
	})

	writeMail := func(id string, at time.Time) {
		path := filepath.Join(fsq.AgentInboxNew(h.root, "pi"), id+".md")
		if err := os.WriteFile(path, []byte("mail"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	writeLiveness := func(gen string, at time.Time, queuedAttempt string, enqueuedAt time.Time) {
		rec := map[string]any{
			"protocol": wakePiBridgeProtocol, "live": true, "at": at.Format(time.RFC3339Nano),
			"pid": 4242, "process_start": "4242.000000000", "surface": "tui",
			"session_generation": gen, "bridge_revision": 9, "doorbell": true,
		}
		if queuedAttempt != "" {
			rec["queued_doorbell"] = map[string]any{
				"attempt":     queuedAttempt,
				"enqueued_at": enqueuedAt.Format(time.RFC3339Nano),
			}
		}
		raw, _ := json.Marshal(rec)
		path := filepath.Join(dir, "bridge.liveness")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	writeAsk := func(ids []string, gen, decision, reason string, at time.Time) string {
		id := wakePiBridgeAttemptID(ids, at)
		req := wakePiBridgeRequest{
			Protocol: wakePiBridgeProtocol, Op: "doorbell", Attempt: id,
			Generation: gen, PID: 4242, ProcessStart: "4242.000000000",
			Deadline: at.Add(wakePiBridgeDecisionDeadline).Format(time.RFC3339Nano), BridgeRevision: 9,
		}
		for name, v := range map[string]any{
			id + ".json":          req,
			id + ".cohort.json":   wakePiBridgeCohort{Protocol: wakePiBridgeProtocol, Attempt: id, MessageIDs: ids},
			id + ".decision.json": wakePiBridgeDecision{Protocol: wakePiBridgeProtocol, Attempt: id, Decision: decision, Reason: reason},
		} {
			raw, _ := json.Marshal(v)
			if err := os.WriteFile(filepath.Join(doorbellDir, name), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}

	unreadAt := h.now.Add(-5 * time.Minute)
	enqueuedAt := h.now.Add(-2 * time.Minute)
	writeMail("msg-1", unreadAt)
	attemptA := writeAsk([]string{"msg-1"}, "gen-1", "claimed", "", enqueuedAt)

	// Older bridge without queued_doorbell: weaker evidence ("claimed, start unobserved") dated by oldest unread,
	// even if a later ask (same or disjoint cohort) is refused "doorbell already queued".
	writeLiveness("gen-1", h.now, "", time.Time{})
	writeMail("msg-other", unreadAt)
	writeAsk([]string{"msg-other"}, "gen-1", "refused", "doorbell already queued", h.now.Add(-time.Minute))
	claimed := inspectWakeHolds(h.root, "pi", h.now, recipientHoldView).doorbell
	if claimed == nil || claimed.State != "claimed" || claimed.Summary != "claimed, start unobserved" || claimed.AgeSource != "oldest_unread" || claimed.AgeSeconds == nil || *claimed.AgeSeconds != 300 {
		t.Fatalf("claimed without direct queue proof = %+v", claimed)
	}
	_ = os.Remove(filepath.Join(fsq.AgentInboxNew(h.root, "pi"), "msg-other.md"))

	// Direct queue evidence published in bridge.liveness after enqueue succeeds + second wake refused "already queued": one queued doorbell dated by enqueue time.
	writeLiveness("gen-1", h.now, attemptA, enqueuedAt)
	writeAsk([]string{"msg-1"}, "gen-1", "refused", "doorbell already queued", h.now.Add(-time.Minute))
	queued := inspectWakeHolds(h.root, "pi", h.now, recipientHoldView).doorbell
	if queued == nil || queued.State != "queued" || queued.AttemptID != attemptA || queued.Summary != "queued behind current turn" || queued.AgeSource != "enqueued" || queued.AgeSeconds == nil || *queued.AgeSeconds != 120 || queued.Inspect != "amq wake check --me pi" {
		t.Fatalf("queued doorbell = %+v", queued)
	}
	ops := runOpsChecksWithSchema(h.root, "test", false, 1)
	var piOps *opsAgent
	for i := range ops.Agents {
		if ops.Agents[i].Handle == "pi" {
			piOps = &ops.Agents[i]
		}
	}
	if piOps == nil || piOps.DoorbellDelivery == nil || piOps.DoorbellDelivery.State != "queued" || piOps.DoorbellDelivery.AttemptID != attemptA || piOps.DoorbellDelivery.AgeSource != "enqueued" {
		t.Fatalf("doctor ops doorbell_delivery = %+v", piOps)
	}
	checkOut, err := captureStdout(t, func() error {
		return runWakeCheck([]string{"--root", h.root, "--me", "pi", "--json"})
	})
	if err != nil {
		t.Fatalf("wake check --json failed: %v", err)
	}
	var checkDoc struct {
		DeliveryHold     *wakeDeliveryHold     `json:"delivery_hold"`
		DoorbellDelivery *wakeDoorbellDelivery `json:"doorbell_delivery"`
	}
	if err := json.Unmarshal([]byte(checkOut), &checkDoc); err != nil {
		t.Fatalf("decode wake check: %v\n%s", err, checkOut)
	}
	if checkDoc.DeliveryHold != nil || checkDoc.DoorbellDelivery == nil || checkDoc.DoorbellDelivery.State != "queued" || checkDoc.DoorbellDelivery.AttemptID != attemptA {
		t.Fatalf("wake check = %+v", checkDoc)
	}

	// Long turn (53 minutes) with fresh bridge.liveness reaffirming queued_doorbell:
	// stays queued (not retired, not bridge_uncertain) in inspectWakeHolds, wake check, doctor, and the wake loop.
	if existing, err := os.ReadDir(doorbellDir); err == nil {
		for _, e := range existing {
			_ = os.Remove(filepath.Join(doorbellDir, e.Name()))
		}
	}
	longEnqueued := h.now.Add(-53 * time.Minute)
	longAttempt := writeAsk([]string{"msg-1"}, "gen-1", "claimed", "", longEnqueued)
	writeLiveness("gen-1", h.now, longAttempt, longEnqueued)
	longInsp := inspectWakeHolds(h.root, "pi", h.now, recipientHoldView)
	if longInsp.delivery != nil || longInsp.doorbell == nil || longInsp.doorbell.State != "queued" || longInsp.doorbell.AttemptID != longAttempt || longInsp.doorbell.AgeSource != "enqueued" || longInsp.doorbell.AgeSeconds == nil || *longInsp.doorbell.AgeSeconds != 53*60 {
		t.Fatalf("53m reaffirmed queue inspectWakeHolds = delivery=%+v doorbell=%+v", longInsp.delivery, longInsp.doorbell)
	}
	longOps := runOpsChecksWithSchema(h.root, "test", false, 1)
	var piLongOps *opsAgent
	for i := range longOps.Agents {
		if longOps.Agents[i].Handle == "pi" {
			piLongOps = &longOps.Agents[i]
		}
	}
	if piLongOps == nil || piLongOps.DoorbellDelivery == nil || piLongOps.DoorbellDelivery.State != "queued" || piLongOps.DoorbellDelivery.AttemptID != longAttempt {
		t.Fatalf("53m doctor ops = %+v", piLongOps)
	}
	longCheckOut, err := captureStdout(t, func() error {
		return runWakeCheck([]string{"--root", h.root, "--me", "pi", "--json"})
	})
	if err != nil {
		t.Fatalf("53m wake check --json failed: %v", err)
	}
	var longCheckDoc struct {
		DeliveryHold     *wakeDeliveryHold     `json:"delivery_hold"`
		DoorbellDelivery *wakeDoorbellDelivery `json:"doorbell_delivery"`
	}
	if err := json.Unmarshal([]byte(longCheckOut), &longCheckDoc); err != nil {
		t.Fatalf("decode 53m wake check: %v", err)
	}
	if longCheckDoc.DeliveryHold != nil || longCheckDoc.DoorbellDelivery == nil || longCheckDoc.DoorbellDelivery.State != "queued" || longCheckDoc.DoorbellDelivery.AttemptID != longAttempt {
		t.Fatalf("53m wake check = %+v", longCheckDoc)
	}
	// Actual wake loop keeps the 53m reaffirmed attempt without retiring it or flagging uncertain.
	h.cfg.piBridgeLivenessRead = nil
	h.cfg.cohortIDs = []string{"msg-1"}
	h.cfg.piBridgeAttemptsProcessed = map[string]bool{longAttempt: true}
	h.cfg.piBridgeCadenceDone = map[string]bool{longAttempt: true}
	longRes := h.cfg.runPiBridgeDoorbellAttempt(wakePayload{})
	if longRes.outcome != wakePiBridgeBusyHold {
		t.Fatalf("53m wake loop outcome = %v (%+v), want wakePiBridgeBusyHold", longRes.outcome, longRes)
	}
	if _, err := os.Stat(filepath.Join(doorbellDir, longAttempt+".json")); err != nil {
		t.Fatalf("53m wake loop retired reaffirmed attempt: %v", err)
	}
	// Removing queued_doorbell from liveness restores 10m unconfirmed-claim uncertainty.
	writeLiveness("gen-1", h.now, "", time.Time{})
	unconfirmedInsp := inspectWakeHolds(h.root, "pi", h.now, recipientHoldView)
	if unconfirmedInsp.delivery == nil || unconfirmedInsp.doorbell != nil {
		t.Fatalf("53m unconfirmed claim inspectWakeHolds = delivery=%+v doorbell=%+v; want uncertain hold", unconfirmedInsp.delivery, unconfirmedInsp.doorbell)
	}
	attemptA = longAttempt
	enqueuedAt = longEnqueued

	// Displaced generation cannot keep positive queue indication.
	writeLiveness("gen-2", h.now, attemptA, enqueuedAt)
	if got := inspectWakePiBridgeDelivery(h.root, "pi", h.now); got != nil {
		t.Fatalf("displaced generation kept positive indication: %+v", got)
	}

	// Stale heartbeat cannot keep positive queue indication.
	writeLiveness("gen-1", h.now.Add(-8*time.Second), attemptA, enqueuedAt)
	if got := inspectWakePiBridgeDelivery(h.root, "pi", h.now); got != nil {
		t.Fatalf("stale heartbeat kept positive indication: %+v", got)
	}

	// Unrelated cohort (msg-1 drained, only msg-2 unread) cannot keep positive queue indication.
	writeLiveness("gen-1", h.now, attemptA, enqueuedAt)
	_ = os.Remove(filepath.Join(fsq.AgentInboxNew(h.root, "pi"), "msg-1.md"))
	writeMail("msg-2", h.now.Add(-time.Minute))
	if got := inspectWakePiBridgeDelivery(h.root, "pi", h.now); got != nil {
		t.Fatalf("unrelated cohort kept positive indication: %+v", got)
	}
	writeMail("msg-1", unreadAt)

	// Matching message_start ends the pending queued indication and transitions to turn_running.
	startedAt := h.now.Add(-30 * time.Second)
	resRaw, _ := json.Marshal(map[string]any{"protocol": wakePiBridgeProtocol, "accepted": true, "attempt": attemptA, "at": startedAt.Format(time.RFC3339Nano)})
	if err := os.WriteFile(filepath.Join(doorbellDir, attemptA+".result.json"), resRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	updatedAt := h.now.Add(-10 * time.Second)
	turnRaw, _ := json.Marshal(map[string]any{"protocol": wakePiBridgeProtocol, "attempt": attemptA, "phase": "running", "generation": "gen-1", "pid": 4242, "updatedAt": updatedAt.Format(time.RFC3339Nano)})
	if err := os.WriteFile(filepath.Join(doorbellDir, attemptA+".turn.json"), turnRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	writeLiveness("gen-1", h.now, "", time.Time{})
	running := inspectWakePiBridgeDelivery(h.root, "pi", h.now)
	if running == nil || running.State != "turn_running" || running.Summary != "doorbell turn running" || running.AgeSource != "started" || running.AgeSeconds == nil || *running.AgeSeconds != 30 {
		t.Fatalf("running doorbell turn = %+v", running)
	}

	// The floor observed a running turn without an acceptance timestamp.
	result, err := json.Marshal(map[string]any{"protocol": wakePiBridgeProtocol, "accepted": true, "attempt": attemptA})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(doorbellDir, attemptA+".result.json"), result, 0o600); err != nil {
		t.Fatal(err)
	}
	updated := inspectWakePiBridgeDelivery(h.root, "pi", h.now)
	if updated == nil || updated.AgeSource != "turn_updated" || updated.ObservedAt != updatedAt.Format(time.RFC3339Nano) || updated.AgeSeconds == nil || *updated.AgeSeconds != 10 || updated.description() != "doorbell turn running (last updated 10s ago)" {
		t.Fatalf("running turn without a start time = %+v", updated)
	}

	// Dropped follow-up (accepted: false, no running turn) leaves no positive indication even if the second wake's refusal lingers.
	_ = os.Remove(filepath.Join(doorbellDir, attemptA+".turn.json"))
	dropRaw, _ := json.Marshal(map[string]any{"protocol": wakePiBridgeProtocol, "accepted": false, "attempt": attemptA, "reason": "pi aborted before starting the queued doorbell", "at": h.now.Format(time.RFC3339Nano)})
	if err := os.WriteFile(filepath.Join(doorbellDir, attemptA+".result.json"), dropRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := inspectWakePiBridgeDelivery(h.root, "pi", h.now); got != nil {
		t.Fatalf("dropped follow-up kept positive indication: %+v", got)
	}
}

// newestWakePiBridgeAttempt names the newest published ask.
func newestWakePiBridgeAttempt(h *wakePiBridgeHarness) string {
	var attempt string
	for _, a := range h.publishedRequests() {
		if id := strings.TrimSuffix(a, ".json"); newerPiBridgeAttempt(id, attempt) {
			attempt = id
		}
	}
	return attempt
}

// The budget terminal line goes through a parked plan: a parked cohort's
// non-stacking offer never types on the pi path, so the spent signal would
// be lost and the seat would go quiet with the mail still unread. One
// presentation whose turn stays running does not count, so the cohort parks
// before the failure budget is spent.
func TestWakePiBridgeBudgetLineTypesThroughAParkedCohort(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.capableBridge()
	h.cfg.piBridgeLivenessRead = nil
	// The bridge heartbeats on every cycle so the hold reads a live bridge,
	// not a stale one.
	heartbeat := func() {
		writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "gen-1", 9, true, h.now)
	}
	heartbeat()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	cycle := func(phase string) {
		h.deliver()
		a := newestWakePiBridgeAttempt(h)
		h.respond()
		h.writeBridgeResult(a, true)
		h.writeBridgeTurn(a, phase)
		h.advance(5 * time.Second)
		h.deliver()
	}
	cycle("running")
	for i := 0; i < 3; i++ {
		h.advance(20 * time.Second)
		heartbeat()
		cycle("ended")
	}
	if got := h.cfg.piBridgeFailures; got != 3 {
		t.Fatalf("failures = %d, want 3", got)
	}
	if h.cfg.doorbell.phase != wakeDoorbellParked {
		t.Fatalf("doorbell phase = %v, want parked before the budget line", h.cfg.doorbell.phase)
	}
	// The terminal signal pass: the full fixed line is typed exactly once
	// through the parked plan.
	typed := 0
	for i := 0; i < 8; i++ {
		h.advance(5 * time.Minute)
		heartbeat()
		h.deliver()
		if len(h.typedChunks()) > 0 {
			typed++
		}
	}
	if typed != 1 {
		t.Fatalf("budget line typed %d times, want exactly 1", typed)
	}
	if !h.cfg.piBridgeFailed {
		t.Fatal("the signal was not spent by its confirmed write")
	}
	if got := h.publishedRequests(); len(got) != 0 {
		t.Fatalf("the spent cohort was re-asked: %v", got)
	}
}

// TestWakePiBridgeBudgetLineSurvivesRevivedCohort: real new-mail revives
// spend the lifetime reminder-attempt cap (4 claimed presentations park the
// cohort, then revives take attempts 5..8) before any doorbell turn fails;
// the failure-budget line must still type through those attempts, exactly once.
func TestWakePiBridgeBudgetLineSurvivesRevivedCohort(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.capableBridge()
	heartbeat := func() {
		writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "gen-1", 9, true, h.now)
	}
	heartbeat()
	h.cfg.piBridgeLivenessRead = nil
	h.bridgeDecision = "claimed"
	inbox := t.TempDir()
	var ids []string
	addMail := func(id string) {
		if err := os.WriteFile(filepath.Join(inbox, id+".md"), []byte(id), 0o600); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		cur := map[string]os.FileInfo{}
		for _, x := range ids {
			info, err := os.Stat(filepath.Join(inbox, x+".md"))
			if err != nil {
				t.Fatal(err)
			}
			cur[x+".md"] = info
		}
		h.pending = cur
		h.cfg.cohortIDs = append([]string(nil), ids...)
	}
	newest := func() string {
		var attempt string
		for _, a := range h.publishedRequests() {
			if id := strings.TrimSuffix(a, ".json"); newerPiBridgeAttempt(id, attempt) {
				attempt = id
			}
		}
		return attempt
	}
	cycle := func(phase string) bool {
		before := newest()
		heartbeat()
		h.deliver()
		a := newest()
		if a == "" || a == before {
			return false
		}
		h.respond()
		h.writeBridgeResult(a, true)
		h.writeBridgeTurn(a, phase)
		h.advance(5 * time.Second)
		h.deliver()
		return true
	}
	addMail("m0")
	h.deliverPending()
	// Four claimed presentations park the cohort; turns stay running so
	// the failure budget is intact.
	for i := 0; i < 4; i++ {
		h.advance(5 * time.Minute)
		cycle("running")
	}
	if h.cfg.doorbell.phase != wakeDoorbellParked {
		t.Fatalf("setup: doorbell phase = %v, want parked", h.cfg.doorbell.phase)
	}
	if got := h.cfg.piBridgeFailures; got != 0 {
		t.Fatalf("setup: failures = %d, want 0", got)
	}
	if h.cfg.piBridgeFailed {
		t.Fatal("setup: the signal is already spent")
	}
	// Six new messages revive the parked cohort one at a time; each
	// revive spends a lifetime reminder attempt (5..8).
	for i := 1; i <= 6; i++ {
		addMail("m" + string(rune('0'+i)))
		for k := 0; k < 3; k++ {
			h.advance(5 * time.Minute)
			cycle("running")
		}
	}
	if got := h.cfg.doorbell.reminderAttempts; got != wakeDoorbellLifetimeAttemptCap {
		t.Fatalf("setup: reminderAttempts = %d, want %d", got, wakeDoorbellLifetimeAttemptCap)
	}
	// Three failed turns on the unread cohort.
	for i := 0; i < 40 && h.cfg.piBridgeFailures < 3; i++ {
		h.advance(5 * time.Minute)
		cycle("ended")
	}
	if got := h.cfg.piBridgeFailures; got != 3 {
		t.Fatalf("failures = %d, want 3", got)
	}
	if h.cfg.doorbell.phase != wakeDoorbellParked {
		t.Fatalf("doorbell phase = %v, want parked", h.cfg.doorbell.phase)
	}
	h.typedChunks()
	// Exactly one line through the parked plan despite the spent cap.
	typed := 0
	for i := 0; i < 10; i++ {
		h.advance(5 * time.Minute)
		heartbeat()
		h.deliver()
		if len(h.typedChunks()) > 0 {
			typed++
		}
	}
	if typed != 1 {
		t.Fatalf("budget line typed %d times with attempts=%d, want exactly 1", typed, h.cfg.doorbell.reminderAttempts)
	}
	if !h.cfg.piBridgeFailed {
		t.Fatal("the signal was not spent by its confirmed write")
	}
}

// TestWakePiBridgeCountsFailureWithFreshCountState: a fresh wake process can
// meet failure evidence before any decision pass created the count state;
// counting must not panic on the nil map and must still count.
func TestWakePiBridgeCountsFailureWithFreshCountState(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.capableBridge()
	h.cfg.piBridgeLivenessRead = nil
	writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "gen-1", 9, true, h.now)
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.deliver()
	a := newestWakePiBridgeAttempt(h)
	h.respond()
	h.writeBridgeResult(a, true)
	h.writeBridgeTurn(a, "ended")
	h.cfg.piBridgeFailureCounted = nil
	h.cfg.piBridgeAttemptsProcessed = nil
	h.advance(5 * time.Second)
	h.deliver()
	if got := h.cfg.piBridgeFailures; got != 1 {
		t.Fatalf("failures = %d, want 1 from a fresh wake's first collector pass", got)
	}
}

// TestWakePiBridgeSpentBudgetHoldsEveryTerminalWrite: once the one
// doorbell_turns_failed line is spent, no later write - an interrupt key
// for urgent mail included - may reach the terminal.
func TestWakePiBridgeSpentBudgetHoldsEveryTerminalWrite(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.capableBridge()
	h.cfg.piBridgeLivenessRead = nil
	h.cfg.interruptKey = "\x03"
	heartbeat := func() {
		writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "gen-1", 9, true, h.now)
	}
	heartbeat()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	cycle := func(phase string) {
		heartbeat()
		h.deliver()
		a := newestWakePiBridgeAttempt(h)
		h.respond()
		h.writeBridgeResult(a, true)
		h.writeBridgeTurn(a, phase)
		h.advance(5 * time.Second)
		h.deliver()
	}
	cycle("running")
	for i := 0; i < 3; i++ {
		h.advance(20 * time.Second)
		heartbeat()
		cycle("ended")
	}
	for i := 0; i < 10 && !h.cfg.piBridgeFailed; i++ {
		h.advance(5 * time.Minute)
		heartbeat()
		h.deliver()
	}
	if !h.cfg.piBridgeFailed {
		t.Fatal("setup: the budget line was never spent")
	}
	h.typedChunks() // drain the spent line
	// A non-coop pi seat runs the interrupt path for the still-unread
	// cohort on every cooldown window; the spent budget must hold every
	// terminal write.
	h.cfg.wakeOwner = nil
	for i := 0; i < 3; i++ {
		h.advance(90 * time.Second)
		heartbeat()
		h.cfg.lastInterrupt = time.Time{}
		if _, err := injectWakeInterruptKey(h.cfg, []string{"urgent.md"}, h.pendingFiles()); err != nil {
			t.Fatalf("interrupt pass %d: %v", i, err)
		}
		if got := h.typedChunks(); len(got) != 0 {
			t.Fatalf("interrupt pass %d typed after the budget line: %q", i, got)
		}
	}
}

// TestWakePiBridgeBudgetAuthorizesOnlyTheDoorbellLine: at the failure
// budget, before the line is spent, the terminal gate must hold every write
// except the doorbell line and its Enter key.
func TestWakePiBridgeBudgetAuthorizesOnlyTheDoorbellLine(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.capableBridge()
	h.cfg.interruptKey = "\x03"
	h.bridgeDecision = "claimed"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "m0.md"), []byte("m0"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "m0.md"))
	if err != nil {
		t.Fatal(err)
	}
	h.pending = map[string]os.FileInfo{"m0.md": info}
	h.cfg.cohortIDs = []string{"m0"}
	h.deliverPending()
	for i := 0; i < 40 && h.cfg.piBridgeFailures < 3; i++ {
		h.advance(5 * time.Minute)
		before := newestWakePiBridgeAttempt(h)
		h.deliver()
		a := newestWakePiBridgeAttempt(h)
		if a == "" || a == before {
			continue
		}
		h.respond()
		h.writeBridgeResult(a, true)
		h.writeBridgeTurn(a, "ended")
		h.advance(5 * time.Second)
		h.deliver()
	}
	if got := h.cfg.piBridgeFailures; got != 3 {
		t.Fatalf("setup: failures = %d, want 3", got)
	}
	if h.cfg.piBridgeFailed {
		t.Fatal("setup: the line is already spent")
	}
	h.typedChunks()
	h.cfg.wakeOwner = nil
	h.cfg.lastInterrupt = time.Time{}
	if _, err := injectWakeInterruptKey(h.cfg, []string{"urgent.md"}, h.pendingFiles()); err != nil {
		t.Fatalf("interrupt pass: %v", err)
	}
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("interrupt key typed at the failure budget: %q", got)
	}
}

// TestWakePiBridgeBudgetLineTypesInPasteMode: a non-coop pi seat in paste
// mode spends the failure budget; the full pasted doorbell line and its
// submit must still type exactly once - the gate holds only non-doorbell
// writes, never the delivery's own payload.
func TestWakePiBridgeBudgetLineTypesInPasteMode(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Pi
	h.capableBridge()
	h.cfg.piBridgeLivenessRead = nil
	heartbeat := func() {
		writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "startup-generation", 9, true, h.now)
	}
	heartbeat()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	for i := 0; i < 40 && h.cfg.piBridgeFailures < 3; i++ {
		h.advance(5 * time.Minute)
		heartbeat()
		before := newestWakePiBridgeAttempt(h)
		h.deliver()
		a := newestWakePiBridgeAttempt(h)
		if a == "" || a == before {
			continue
		}
		h.respond()
		h.writeBridgeResult(a, true)
		h.writeBridgeTurn(a, "ended")
		h.advance(5 * time.Second)
		h.deliver()
	}
	if got := h.cfg.piBridgeFailures; got != 3 {
		t.Fatalf("setup: failures = %d, want 3", got)
	}
	if h.cfg.piBridgeFailed {
		t.Fatal("setup: the line is already spent")
	}
	h.cfg.wakeOwner = nil
	h.typedChunks()
	var delivered []string
	for i := 0; i < 10; i++ {
		h.advance(5 * time.Minute)
		heartbeat()
		h.deliver()
		delivered = append(delivered, h.typedChunks()...)
	}
	want := []string{
		"\x1b[200~" + harness.Doorbell + "\x1b[201~",
		"\r",
	}
	if !reflect.DeepEqual(delivered, want) {
		t.Fatalf("doorbell delivery typed %q, want exactly the bracketed paste line then its submit", delivered)
	}
	if !h.cfg.piBridgeFailed {
		t.Fatal("the signal was not spent by its confirmed write")
	}
}
