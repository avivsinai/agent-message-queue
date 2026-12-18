package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func wakeDoorbellTestFiles(t *testing.T, names ...string) map[string]os.FileInfo {
	t.Helper()
	dir := t.TempDir()
	current := make(map[string]os.FileInfo, len(names))
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		current[name] = info
	}
	return current
}

func TestWakeDoorbellStateRetriesUntilInboxProgress(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	current := wakeDoorbellTestFiles(t, "a.md", "b.md")
	var state wakeDoorbellState

	plan := state.plan(now, current)
	if !plan.attempt || plan.prompt != coopWakeDoorbell {
		t.Fatalf("initial plan = %#v", plan)
	}
	state.recordAttempt(now)

	plan = state.plan(now.Add(wakeDoorbellRetryBase-time.Millisecond), current)
	if plan.attempt {
		t.Fatalf("early retry plan = %#v", plan)
	}
	plan = state.plan(now.Add(wakeDoorbellRetryBase), current)
	if !plan.attempt || plan.prompt != coopWakeDoorbell {
		t.Fatalf("due retry plan = %#v", plan)
	}

	remaining := map[string]os.FileInfo{"b.md": current["b.md"]}
	plan = state.plan(now.Add(wakeDoorbellRetryBase+time.Millisecond), remaining)
	if !plan.attempt {
		t.Fatalf("progress plan = %#v", plan)
	}
	if state.attempts != 0 || len(state.cohort) != 1 {
		t.Fatalf("progress state = %#v", state)
	}

	if plan = state.plan(now.Add(time.Minute), nil); plan.attempt {
		t.Fatalf("empty inbox plan = %#v", plan)
	}
	if state.phase != wakeDoorbellIdle {
		t.Fatalf("empty inbox state = %#v", state)
	}
}

// The 2026-11-30 model outage (sd9k) spent the presented-attempt budget;
// mailbox progress alone could not wake a parked pi bridge seat afterward.
// The test drives the cohort and its normal deadline, with no wake process.
func TestParkedCohortOffersNonStackingDeliveryAtBound(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	current := wakeDoorbellTestFiles(t, "pending.md")
	var state wakeDoorbellState
	state.plan(now, current)
	budget := state.attemptBudget
	for attempt := uint(0); attempt < budget; attempt++ {
		state.recordAttempt(now)
	}
	if state.phase != wakeDoorbellParked || state.attemptBudget != budget {
		t.Fatalf("setup state = %#v, want original budget %d and parked", state, budget)
	}
	firstOffer := now.Add(wakeDoorbellAttentionRetryMax)
	if deadline, ok := state.nextDeadline(); !ok || !deadline.Equal(firstOffer) {
		t.Fatalf("deadline = %v, %v, want %v", deadline, ok, firstOffer)
	}
	before := state.plan(firstOffer.Add(-time.Millisecond), current)
	if before.attempt || before.nonStackingOnly {
		t.Fatalf("plan before bound = %#v, want no attempt", before)
	}
	atBound := state.plan(firstOffer, current)
	if !atBound.attempt || !atBound.nonStackingOnly || atBound.prompt != coopWakeDoorbell {
		t.Fatalf("plan at bound = %#v, want a non-stacking doorbell", atBound)
	}
	state.recordParkedOffer(firstOffer)
	if state.phase != wakeDoorbellParked || state.parkedOffers != 1 || state.reminderAttempts != budget || state.attemptBudget != budget {
		t.Fatalf("offered state = %#v, want parked, one additional offer, unchanged reminder budget", state)
	}
	if got := state.nextParkedOffer; !got.Equal(firstOffer.Add(wakeDoorbellAttentionRetryMax)) {
		t.Fatalf("next offer = %v", got)
	}
	if plan := state.plan(firstOffer.Add(wakeDoorbellAttentionRetryMax-time.Millisecond), current); plan.attempt {
		t.Fatalf("early repeat = %#v", plan)
	}
	if plan := state.plan(firstOffer.Add(wakeDoorbellAttentionRetryMax), current); !plan.nonStackingOnly {
		t.Fatalf("next offer plan = %#v", plan)
	}

	// A busy draft defers delivery without spending the promotion or moving
	// the parked offer onto the two-minute retry ladder
	// (agent-message-queue-pnes).
	busyAt := firstOffer.Add(wakeDoorbellAttentionRetryMax)
	wantOffer := busyAt.Add(wakeDoorbellAttentionRetryMax)
	beforePromotion := state.reminderAttempts
	state.recordDeferredInputAttempt(busyAt)
	state.recordDeferredInputAttempt(busyAt)
	if got := state.nextParkedOffer; !got.Equal(wantOffer) {
		t.Fatalf("parked offer after busy input = %v, want %v", got, wantOffer)
	}
	if state.reminderAttempts != beforePromotion {
		t.Fatalf("busy input spent the promotion: %d -> %d", beforePromotion, state.reminderAttempts)
	}
}

func TestWakeDoorbellStateInjectedAcknowledgementSuppressesUnchangedCohort(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	first := wakeDoorbellTestFiles(t, "a.md", "b.md")
	var state wakeDoorbellState

	if plan := state.plan(now, first); !plan.attempt {
		t.Fatalf("initial plan = %#v", plan)
	}
	state.recordInjected(first)
	if state.phase != wakeDoorbellAnnounced {
		t.Fatalf("acknowledged phase = %v, want announced", state.phase)
	}
	if _, ok := state.nextDeadline(); ok {
		t.Fatal("acknowledged cohort retained a retry deadline")
	}
	if plan := state.plan(now.Add(10*wakeDoorbellRetryMax), first); plan.attempt {
		t.Fatalf("unchanged acknowledged cohort retried: %#v", plan)
	}

	remaining := map[string]os.FileInfo{"b.md": first["b.md"]}
	if plan := state.plan(now.Add(time.Second), remaining); plan.attempt {
		t.Fatalf("partial drain reannounced remaining cohort: %#v", plan)
	}
	if !sameKnownWakeCohort(state.cohort, remaining) {
		t.Fatalf("partial drain did not rebase announced cohort: %#v", state)
	}

	added := wakeDoorbellTestFiles(t, "c.md")
	expanded := map[string]os.FileInfo{
		"b.md": remaining["b.md"],
		"c.md": added["c.md"],
	}
	if plan := state.plan(now.Add(2*time.Second), expanded); !plan.attempt {
		t.Fatalf("new physical message did not rearm doorbell: %#v", plan)
	}
	state.recordInjected(expanded)
	if plan := state.plan(now.Add(3*time.Second), expanded); plan.attempt {
		t.Fatalf("expanded acknowledged cohort retried: %#v", plan)
	}
}
