//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
