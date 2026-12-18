package cli

import (
	"fmt"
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
	if state.phase != wakeDoorbellParked {
		t.Fatalf("urgent reminder did not re-park: phase=%v", state.phase)
	}
	// Recording the already-planned urgent reminder spends its budget and
	// re-parks it; the cleared nextParkedOffer is refreshed at this park.
	current["normal"] = wakeDoorbellTestFiles(t, "normal")["normal"]
	next := state.plan(now.Add(wakeDoorbellRetryMax+time.Second), current)
	if !next.attempt || next.nonStackingOnly {
		t.Fatalf("parked offers ate ordinary revivals: budget=%d phase=%v plan=%+v", state.attemptBudget, state.phase, next)
	}
}

// Observed case in the PR body: on 2026-12-17, a seat went idle with unread
// mail and received no reminder until new mail arrived 27 minutes later.
func TestParkedTerminalOfferPromotesOnce(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.send("pending", "normal")
	for i := 0; h.cfg.doorbell.phase != wakeDoorbellParked && i < 20; i++ {
		h.scan(h.cfg)
		h.rings()
		h.advance(wakeDoorbellRetryMax)
	}
	h.advance(wakeDoorbellAttentionRetryMax)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("first parked offer rang %d times, want one full reminder", got)
	}
	for range 2 {
		h.advance(wakeDoorbellAttentionRetryMax)
		h.scan(h.cfg)
		if got := h.rings(); got != 0 {
			t.Fatalf("unchanged cohort rang %d more times, want zero", got)
		}
	}
	h.send("new-message", "normal")
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("new message rang %d times, want one", got)
	}
	h.advance(wakeDoorbellAttentionRetryMax)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("new cohort's first offer rang %d times, want one", got)
	}

	// The lifetime cap still wins over a promoted offer. At the cap, new
	// messages join the parked cohort but cannot authorize more typing.
	h.cfg.doorbell.attemptBudget = wakeDoorbellLifetimeAttemptCap
	for i := range 3 {
		h.send(fmt.Sprintf("capped-%d", i), "normal")
		h.scan(h.cfg)
		h.advance(wakeDoorbellAttentionRetryMax)
		h.scan(h.cfg)
		if got := h.rings(); got != 0 {
			t.Fatalf("capped addition %d rang %d times, want zero", i, got)
		}
	}
}

// The observed case must still respect a dialog: a blocked promotion remains
// available after the dialog closes instead of being spent by the hold.
func TestBlockedParkedTerminalOfferRemainsAvailable(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.send("pending", "normal")
	for i := 0; h.cfg.doorbell.phase != wakeDoorbellParked && i < 20; i++ {
		h.scan(h.cfg)
		h.rings()
		h.advance(wakeDoorbellRetryMax)
	}
	h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) { return wakeDialogOpen, nil }
	h.advance(wakeDoorbellAttentionRetryMax)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("open dialog received %d reminders", got)
	}
	h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) { return wakeDialogClosed, nil }
	h.advance(wakeDialogRecheck)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("closed dialog left %d reminders, want the one held promotion", got)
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
