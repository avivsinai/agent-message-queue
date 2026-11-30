package cli

import (
	"testing"
	"time"
)

// Regression sd9k review: parked offers must not spend the independent
// ordinary-addition budget retained by an urgent repark.
// Regression sd9k unknown dialog: hold the offer at the real notification
// boundary; the ordinary deferred/held-hook path would charge and spin.

func TestReviewParkedOffersPreserveAdditionAfterUrgent(t *testing.T) {
	current := wakeDoorbellTestFiles(t, "original")
	state := wakeDoorbellState{}
	now := time.Date(2026, 11, 30, 17, 22, 0, 0, time.UTC)
	state.arm(current)
	for range wakeDoorbellInitialAttemptBudget {
		state.recordAttempt(now)
	}
	for range 3 {
		now = now.Add(wakeDoorbellAttentionRetryMax)
		plan := state.plan(now, current)
		if !plan.nonStackingOnly {
			t.Fatalf("offer plan = %+v", plan)
		}
		state.recordParkedOffer(now)
	}
	current["urgent"] = wakeDoorbellTestFiles(t, "urgent")["urgent"]
	state.reviveParkedCohortForUrgent(current)
	state.recordAttempt(now)
	if deadline := state.nextParkedOffer; !deadline.IsZero() {
		t.Fatalf("revival retained parked offer deadline %v", deadline)
	}
	if state.phase != wakeDoorbellRetrying {
		t.Fatalf("urgent record should rearm the one allowed retry, got phase %v", state.phase)
	}
	nextPark := state.plan(now.Add(wakeDoorbellRetryMax), current)
	if !nextPark.attempt || nextPark.nonStackingOnly {
		t.Fatalf("urgent record must arm one ordinary reminder first: %+v", nextPark)
	}
	state.recordAttempt(now.Add(wakeDoorbellRetryMax))
	if state.phase != wakeDoorbellParked {
		t.Fatalf("urgent attempt should repark its cohort, got %v", state.phase)
	}
	current["normal"] = wakeDoorbellTestFiles(t, "normal")["normal"]
	next := state.plan(now.Add(wakeDoorbellRetryMax+time.Second), current)
	if !next.attempt || next.nonStackingOnly {
		t.Fatalf("parked offers ate ordinary revivals: budget=%d phase=%v plan=%+v", state.attemptBudget, state.phase, next)
	}
}

func TestReviewUnknownDialogDefersDueParkedOffer(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.send("pending", "normal")
	for i := 0; h.cfg.doorbell.phase != wakeDoorbellParked && i < 20; i++ {
		h.scan(h.cfg)
		h.rings()
		h.advance(wakeDoorbellRetryMax)
	}
	if h.cfg.doorbell.phase != wakeDoorbellParked {
		t.Fatal("setup: cohort did not park")
	}
	h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) { return wakeDialogUnknown, nil }
	h.now = h.deadline()
	before := h.cfg.doorbell.attempts
	h.scan(h.cfg)
	if deadline := h.deadline(); !deadline.After(h.now) || h.cfg.doorbell.attempts != before || h.rings() != 0 {
		t.Fatalf("unknown dialog hold left deadline=%s now=%s and used attempts %d -> %d", deadline, h.now, before, h.cfg.doorbell.attempts)
	}
}
