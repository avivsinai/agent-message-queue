package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// Review of busyDoorbell: a host application that embeds pi runs under its own
// name, so its wake has harness "other" and never asked for the urgent line
// that the live bridge advertised.
func TestWakePiBridgeUrgentSteerFollowsTheLiveBridgeNotTheHarnessName(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.cfg.harness = harness.Other
	h.cfg.cohortIDs = []string{"u-1"}
	h.cfg.cohortUrgentIDs = []string{"u-1"}
	h.cfg.piBridgeLivenessRead = nil // read real bridge.liveness from disk
	h.capableBridge()
	h.bridgeDecision = "claimed"
	writePiBridgeLivenessFile(t, h.root, h.cfg.me, 4242, "gen-1", 13, true, h.now)
	h.deliverPending()
	h.presentViaBridge()
	h.advance(wakeDoorbellRetryBase) // the steer goes with the next attempt

	requests := h.publishedRequests()
	if len(requests) != 1 {
		t.Fatalf("doorbell requests = %v, want one", requests)
	}
	path := filepath.Join(h.root, "agents", h.cfg.me, "extensions", "pi-bridge", "bridge.liveness")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record["urgent_steer"] = 10
	record["queued_doorbell"] = map[string]any{
		"attempt": strings.TrimSuffix(requests[0], ".json"), "enqueued_at": h.now.UTC().Format(time.RFC3339Nano),
	}
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, h.now, h.now); err != nil {
		t.Fatal(err)
	}
	h.deliver()
	request := filepath.Join(wakePiBridgeUrgentSteerDir(h.root, h.cfg.me, "gen-1"), wakePiBridgeUrgentCohort([]string{"u-1"})+".json")
	if _, err := os.Stat(request); err != nil {
		t.Fatalf("the wake did not ask an advertising bridge for the urgent line: %v", err)
	}
}

// Urgent headers are selected from a real inbox. A queued claimed doorbell
// permits one request; its persistent result is the uncertainty fence.
func TestWakePiBridgeUrgentSteerFromRealHeaders(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	scan := *h.cfg
	for _, tc := range []struct{ id, priority string }{{"u-1", "urgent"}, {"n-1", "normal"}} {
		msg := format.Message{Header: format.Header{
			Schema: 1, ID: tc.id, From: "peer", To: []string{"codex"},
			Thread: "p2p/codex__peer", Subject: tc.id, Priority: tc.priority,
			Created: "2026-12-10T00:00:00Z",
		}}
		data, err := msg.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := deliverToInboxForTest(t, h.root, "codex", tc.id+".md", data); err != nil {
			t.Fatal(err)
		}
	}
	if err := notifyNewMessages(&scan); err != nil {
		t.Fatal(err)
	}
	if len(scan.cohortUrgentIDs) != 1 || scan.cohortUrgentIDs[0] != "u-1" {
		t.Fatalf("urgent headers = %v, want u-1 only", scan.cohortUrgentIDs)
	}
	h.cfg.harness = harness.Pi
	h.cfg.cohortIDs = scan.cohortIDs
	h.cfg.cohortUrgentIDs = scan.cohortUrgentIDs
	h.capableBridge()
	h.live.State = piBridgeLivenessLive
	h.live.BridgeRevision = 10
	h.live.UrgentSteer = 10
	h.bridgeDecision = "claimed"
	h.deliverPending()
	// Regression from jxiy live acceptance: presentation spends the
	// attempt's cadence before urgent publication revalidates the same claim.
	// A second cadence decision returns BusyHold and suppresses the steer.
	h.deliver() // publish the doorbell ask
	h.respond()
	accepted := h.cfg.runPiBridgeDoorbellAttempt(wakePayload{})
	if accepted.outcome != wakePiBridgePresented {
		t.Fatalf("initial presentation = %+v", accepted)
	}
	attempt := accepted.attemptID
	h.cfg.collectPiBridgeResults()
	h.live.QueuedDoorbell = &wakePiBridgeQueuedDoorbell{Attempt: attempt, EnqueuedAt: h.now}
	if !h.cfg.piBridgeCadenceDone[attempt] {
		t.Fatal("fixture did not record the initial presentation cadence")
	}
	h.cfg.maybePublishPiUrgentSteer(accepted, h.now)
	cohort := wakePiBridgeUrgentCohort([]string{"u-1"})
	steerDir := wakePiBridgeUrgentSteerDir(h.root, "codex", "gen-1")
	data, err := os.ReadFile(filepath.Join(steerDir, cohort+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var request wakePiBridgeUrgentSteerRequest
	if json.Unmarshal(data, &request) != nil || len(request.MessageIDs) != 1 || request.MessageIDs[0] != "u-1" || request.DoorbellAttempt != attempt || request.Generation != "gen-1" || request.HeldReason == "" {
		t.Fatalf("urgent steer request = %s", data)
	}
	// Review regression on 40a193047: revalidation must still refuse a newly
	// uncertain owner and a claim whose result has already completed. Neither
	// case may publish even while the old queue attestation remains visible.
	if err := os.Remove(filepath.Join(steerDir, cohort+".json")); err != nil {
		t.Fatal(err)
	}
	h.proofErr = os.ErrPermission
	h.cfg.maybePublishPiUrgentSteer(accepted, h.now)
	if _, err := os.Stat(filepath.Join(steerDir, cohort+".json")); !os.IsNotExist(err) {
		t.Fatalf("owner proof loss published a steer: %v", err)
	}
	h.ownerDead = true
	h.cfg.maybePublishPiUrgentSteer(accepted, h.now)
	if _, err := os.Stat(filepath.Join(steerDir, cohort+".json")); !os.IsNotExist(err) {
		t.Fatalf("exited owner published a steer: %v", err)
	}
	h.ownerDead = false
	h.proofErr = nil
	resultPath := filepath.Join(h.root, "agents", "codex", "extensions", "pi-bridge", "doorbell", attempt+".result.json")
	resultEvidence, err := json.Marshal(map[string]any{"protocol": wakePiBridgeProtocol, "attempt": attempt, "accepted": true})
	if err != nil || os.WriteFile(resultPath, resultEvidence, 0o600) != nil {
		t.Fatal(err)
	}
	h.cfg.maybePublishPiUrgentSteer(accepted, h.now)
	if _, err := os.Stat(filepath.Join(steerDir, cohort+".json")); !os.IsNotExist(err) {
		t.Fatalf("completed claim published a steer: %v", err)
	}
	if err := os.Remove(resultPath); err != nil {
		t.Fatal(err)
	}
	h.cfg.maybePublishPiUrgentSteer(accepted, h.now)
	if _, err := os.Stat(filepath.Join(steerDir, cohort+".json")); err != nil {
		t.Fatalf("restored valid claim did not steer: %v", err)
	}
	h.cfg.maybePublishPiUrgentSteer(accepted, h.now)
	entries, err := os.ReadDir(steerDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("request repeated: %v %v", entries, err)
	}
	result := wakePiBridgeUrgentSteerResult{Protocol: wakePiBridgeProtocol, Op: "urgent_steer", Generation: "gen-1", Cohort: cohort, SubmittedAt: h.now.Format(time.RFC3339)}
	data, err = json.Marshal(result)
	if err != nil || os.WriteFile(filepath.Join(steerDir, cohort+".result.json"), data, 0o600) != nil {
		t.Fatal(err)
	}
	logged := captureWakeStderr(t, func() {
		h.cfg.maybePublishPiUrgentSteer(accepted, h.now)
		h.cfg.notePiBridgeUrgentSteerResult(*h.live)
		h.cfg.notePiBridgeUrgentSteerResult(*h.live)
	})
	if strings.Contains(logged, "asked the Pi bridge") || strings.Count(logged, "took the urgent steer") != 1 {
		t.Fatalf("result was resent or logged repeatedly: %q", logged)
	}
	rev9 := newWakePiBridgeHarness(t)
	rev9.cfg.harness = harness.Pi
	rev9.capableBridge()
	rev9.live.State = piBridgeLivenessLive
	rev9.live.BridgeRevision = 9
	rev9.cfg.cohortIDs = []string{"u-1"}
	rev9.cfg.cohortUrgentIDs = []string{"u-1"}
	logged = captureWakeStderr(t, func() {
		rev9.cfg.maybePublishPiUrgentSteer(wakePiBridgeDoorbellResult{outcome: wakePiBridgeBusyHold}, rev9.now)
		rev9.cfg.maybePublishPiUrgentSteer(wakePiBridgeDoorbellResult{outcome: wakePiBridgeBusyHold}, rev9.now)
	})
	if strings.Count(logged, "urgent steer unavailable: bridge revision 9") != 1 {
		t.Fatalf("old bridge diagnostic = %q", logged)
	}
}

// Review of the busy host: pi holds one queued doorbell and refuses the ask
// for later mail until the run ends. The urgent mail behind that refusal then
// waited for the answer of the turn.
func TestWakePiBridgeUrgentSteerUsesTheDoorbellThatPiAlreadyHolds(t *testing.T) {
	for _, tc := range []struct {
		name            string
		first, second   []string // unread mail at each doorbell ask
		urgent          []string // urgent mail at the second ask
		firstWasNoticed bool
	}{
		{name: "second urgent mail", first: []string{"u-1"}, second: []string{"u-2"}, urgent: []string{"u-2"}, firstWasNoticed: true},
		{name: "two later urgent mails together", first: []string{"u-1"}, second: []string{"u-2", "u-3"}, urgent: []string{"u-2", "u-3"}, firstWasNoticed: true},
		{name: "urgent mail after normal mail", first: []string{"n-1"}, second: []string{"n-1", "u-1"}, urgent: []string{"u-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakePiBridgeHarness(t)
			h.capableBridge()
			h.live.State = piBridgeLivenessLive
			h.live.BridgeRevision = 13
			h.live.UrgentSteer = 10
			h.cfg.cohortIDs = tc.first
			if tc.firstWasNoticed {
				h.cfg.cohortUrgentIDs = tc.first
			}
			h.bridgeDecision = "claimed"
			h.deliverPending()
			h.presentViaBridge()
			held := strings.TrimSuffix(h.publishedRequests()[0], ".json")
			h.live.QueuedDoorbell = &wakePiBridgeQueuedDoorbell{Attempt: held, EnqueuedAt: h.now}

			h.pending = wakeDoorbellTestFiles(t, "later.md")
			h.cfg.cohortIDs, h.cfg.cohortUrgentIDs = tc.second, tc.urgent
			h.bridgeDecision, h.bridgeReason = "refused", "doorbell already queued"
			for range 2 {
				h.advance(3 * time.Second)
				h.deliver()
				h.respond()
			}
			h.advance(3 * time.Second)
			h.deliver()

			data, err := os.ReadFile(filepath.Join(wakePiBridgeUrgentSteerDir(h.root, "codex", "gen-1"), wakePiBridgeUrgentCohort(tc.urgent)+".json"))
			if err != nil {
				t.Fatalf("no urgent line was asked for: %v", err)
			}
			var request wakePiBridgeUrgentSteerRequest
			if err := json.Unmarshal(data, &request); err != nil || request.DoorbellAttempt != held || !slices.Equal(request.MessageIDs, tc.urgent) {
				t.Fatalf("urgent steer request = %s (%v), want attempt %s for %v", data, err, held, tc.urgent)
			}
			if typed := h.typedChunks(); len(typed) != 0 {
				t.Fatalf("the wake typed into pi: %q", typed)
			}
		})
	}
}

// wakePiBridgeClaimedUrgentMail puts two urgent mails in the real inbox and
// stops where pi claimed and queued their doorbell, before a pass of the wake
// recorded that claim. It returns the path of the request for the urgent line.
func wakePiBridgeClaimedUrgentMail(t *testing.T, h *wakePiBridgeHarness) string {
	t.Helper()
	h.capableBridge()
	h.live.State = piBridgeLivenessLive
	h.live.BridgeRevision = 13
	h.live.UrgentSteer = 10
	h.bridgeDecision = "claimed"
	ids := []string{"u-1", "u-2"}
	for _, id := range ids {
		msg := format.Message{Header: format.Header{
			Schema: 1, ID: id, From: "peer", To: []string{"codex"},
			Thread: "p2p/codex__peer", Subject: id, Priority: format.PriorityUrgent,
			Created: "2026-12-24T00:00:00Z",
		}}
		data, err := msg.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := deliverToInboxForTest(t, h.root, "codex", id+".md", data); err != nil {
			t.Fatal(err)
		}
	}
	if err := notifyNewMessages(h.cfg); err != nil {
		t.Fatal(err)
	}
	h.respond()
	requests := h.publishedRequests()
	if len(requests) != 1 {
		t.Fatalf("doorbell requests = %v, want one", requests)
	}
	h.live.QueuedDoorbell = &wakePiBridgeQueuedDoorbell{Attempt: strings.TrimSuffix(requests[0], ".json"), EnqueuedAt: h.now}
	return filepath.Join(wakePiBridgeUrgentSteerDir(h.root, "codex", "gen-1"), wakePiBridgeUrgentCohort(ids)+".json")
}

// Live run of two urgent mails during one tool of 5 s: the pass that recorded
// pi's claim moved the next attempt 5 s away, and the urgent line came one or
// two tools late. An open permission question still holds the line.
func TestWakePiBridgeUrgentSteerGoesWithTheClaim(t *testing.T) {
	for _, tc := range []struct {
		name   string
		dialog wakeDialogState
		asks   bool
	}{
		{name: "no dialog", dialog: wakeDialogClosed, asks: true},
		{name: "open dialog", dialog: wakeDialogOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakePiBridgeHarness(t)
			request := wakePiBridgeClaimedUrgentMail(t, h)
			dialog := tc.dialog
			h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) { return dialog, nil }
			h.advance(wakeDialogRecheck)
			if err := notifyNewMessages(h.cfg); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(request); (err == nil) != tc.asks {
				t.Fatalf("urgent line asked for with the claim = %v (%v), want %v", err == nil, err, tc.asks)
			}
			dialog = wakeDialogClosed
			h.advance(wakeDoorbellRetryBase)
			if err := notifyNewMessages(h.cfg); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(request); err != nil {
				t.Fatalf("no urgent line was asked for after the dialog closed: %v", err)
			}
		})
	}
}
