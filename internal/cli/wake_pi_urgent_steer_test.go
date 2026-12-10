package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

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
	attempt := wakePiBridgeAttemptID(scan.cohortIDs, h.now)
	h.live.QueuedDoorbell = &wakePiBridgeQueuedDoorbell{Attempt: attempt, EnqueuedAt: h.now}
	h.bridgeDecision = "claimed"
	req, err := json.Marshal(wakePiBridgeRequest{Protocol: wakePiBridgeProtocol, Op: "doorbell", Attempt: attempt, Generation: "gen-1", PID: 4242, ProcessStart: h.cfg.wakeOwner.ProcessStart})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(fsq.AgentBase(h.root, "codex"), "extensions", "pi-bridge", "doorbell")
	if os.MkdirAll(dir, 0o700) != nil || os.WriteFile(filepath.Join(dir, attempt+".json"), req, 0o600) != nil {
		t.Fatal("publish doorbell request")
	}
	h.respond()
	accepted := wakePiBridgeDoorbellResult{outcome: wakePiBridgePresented, attemptID: attempt}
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
