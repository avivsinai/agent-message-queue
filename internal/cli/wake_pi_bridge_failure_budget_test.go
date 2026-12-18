package cli

import (
	"strings"
	"testing"
	"time"
)

// TestDecidePiBridgeStopsReaskingAfterRepeatedFailedDoorbells is the live
// amit15 finding: every doorbell turn starts and then dies without draining
// the mail (the model aborts mid-turn), so each ended attestation over the
// still-unread cohort re-arms the ask ladder and the wake publishes a new
// ask forever, for hours. After the failure budget of three consecutive
// failed doorbell turns, the wake stops re-asking: one terminal full-line
// doorbell fires once (the operator signal), every later pass holds
// quietly, and a drain that empties the cohort resets the count so a new
// cohort starts at zero. The legacy pre-revision-9 busy refusal carries no
// drop evidence and does not count.
func TestDecidePiBridgeStopsReaskingAfterRepeatedFailedDoorbells(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	h.capableBridge()
	h.bridgeDecision = "claimed"
	h.deliverPending()
	h.deliver() // publish A
	h.respond() // pi claims and accepts
	attemptA := strings.TrimSuffix(h.publishedRequests()[0], ".json")
	h.writeBridgeResult(attemptA, true)
	h.writeBridgeTurn(attemptA, "ended")
	h.advance(5 * time.Second)
	h.deliver() // the counting pass reads the ended attestation; the collector then prunes
	if got := h.cfg.piBridgeFailures; got != 1 {
		t.Fatalf("failures after ended turn A = %d, want 1", got)
	}
	// The legacy busy refusal that a non-doorbell busy turn takes carries
	// no drop evidence and does not count.
	h.bridgeDecision = "refused"
	h.respond()
	h.advance(2 * time.Second)
	h.deliver()
	if got := h.typedChunks(); len(got) != 0 {
		t.Fatalf("a failed doorbell turn typed into the terminal: %q", got)
	}
	if got := h.cfg.piBridgeFailures; got != 1 {
		t.Fatalf("failures after legacy refusal = %d, want 1 (legacy refusal does not count)", got)
	}

	// Two more failed doorbell turns: each re-ask is claimed and accepted,
	// each turn ends, and the mail never drains. The budget is three.
	for i := 0; i < 2; i++ {
		h.bridgeDecision = "claimed"
		h.advance(12 * time.Second)
		h.deliver() // publish the re-ask past the cohort's retry backoff
		asks := h.publishedRequests()
		if len(asks) != 1 {
			t.Fatalf("cycle %d: asks on disk %v, want one re-ask", i+2, asks)
		}
		attempt := strings.TrimSuffix(asks[0], ".json")
		h.respond() // pi claims and accepts
		h.writeBridgeResult(attempt, true)
		h.writeBridgeTurn(attempt, "ended")
		h.advance(5 * time.Second)
		h.deliver() // the count for this turn lands before its group is pruned
		if got := h.cfg.piBridgeFailures; got != i+2 {
			t.Fatalf("cycle %d: failures = %d, want %d", i+2, got, i+2)
		}
	}
	if got := h.cfg.piBridgeFailures; got != 3 {
		t.Fatalf("failures after three ended turns = %d, want 3", got)
	}

	// At the budget the next pass takes the terminal path once: the full
	// fixed doorbell line is typed (the operator signal), and no new ask
	// is published for this cohort.
	h.advance(20 * time.Second)
	h.deliver()
	if asks := h.publishedRequests(); len(asks) != 0 {
		t.Fatalf("asks after the budget = %v, want no new ask for the spent cohort", asks)
	}
	if !h.fullLineTyped() {
		t.Fatalf("the terminal signal did not type the full fixed line: %q", h.typedChunks())
	}

	// Every later pass holds quietly: no typing, no new ask.
	for i := 0; i < 5; i++ {
		h.advance(30 * time.Second)
		h.deliver()
		if got := h.publishedRequests(); len(got) != 0 {
			t.Fatalf("pass %d re-asked the spent cohort: %v", i+1, got)
		}
		if got := h.typedChunks(); len(got) != 0 {
			t.Fatalf("pass %d typed after the one terminal signal: %q", i+1, got)
		}
	}

	// A drain resets the count: a new cohort starts at zero and the wake
	// asks its bridge again.
	h.pending = wakeDoorbellTestFiles(h.t, "fresh.md")
	h.cfg.cohortIDs = []string{"fresh"}
	h.deliver()
	if got := h.cfg.piBridgeFailures; got != 0 {
		t.Fatalf("failures after the drain = %d, want 0", got)
	}
	if got := len(h.publishedRequests()); got != 1 {
		t.Fatalf("asks after the drain = %v, want a fresh ask for the new cohort", h.publishedRequests())
	}
}
