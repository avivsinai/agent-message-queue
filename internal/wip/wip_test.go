package wip

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseProfileAndAlpha(t *testing.T) {
	cases := []struct {
		raw       string
		wantProf  Profile
		wantAlpha float64
		wantErr   bool
	}{
		{"", ProfileAggressive, 0.75, false},
		{"  ", ProfileAggressive, 0.75, false},
		{"steady", ProfileSteady, 0.50, false},
		{"STEADY", ProfileSteady, 0.50, false},
		{"aggressive", ProfileAggressive, 0.75, false},
		{"max", ProfileMax, 0.90, false},
		{"turbo", ProfileAggressive, 0.75, true},
	}
	for _, tc := range cases {
		got, err := ParseProfile(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseProfile(%q) err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
		}
		if got != tc.wantProf {
			t.Errorf("ParseProfile(%q) = %q, want %q", tc.raw, got, tc.wantProf)
		}
		if math.Abs(got.Alpha()-tc.wantAlpha) > 1e-9 {
			t.Errorf("Profile(%q).Alpha() = %v, want %v", got, got.Alpha(), tc.wantAlpha)
		}
	}
}

func TestKaplanMeierMedian(t *testing.T) {
	m := func(mins int) time.Duration { return time.Duration(mins) * time.Minute }

	t.Run("empty", func(t *testing.T) {
		if _, ok := KaplanMeierMedian(nil); ok {
			t.Fatal("expected ok=false for empty samples")
		}
	})

	t.Run("all_completed_odd_and_even", func(t *testing.T) {
		odd := []WaitSample{{Wait: m(10)}, {Wait: m(2)}, {Wait: m(6)}}
		got, ok := KaplanMeierMedian(odd)
		if !ok || got != m(6) {
			t.Fatalf("odd median = %v (ok=%v), want 6m", got, ok)
		}
		even := []WaitSample{{Wait: m(2)}, {Wait: m(6)}, {Wait: m(10)}, {Wait: m(20)}}
		got, ok = KaplanMeierMedian(even)
		if !ok || got != m(8) {
			t.Fatalf("even median = %v (ok=%v), want 8m", got, ok)
		}
	})

	t.Run("single_forgotten_pr_does_not_move_median", func(t *testing.T) {
		samples := make([]WaitSample, 0, 16)
		for range 15 {
			samples = append(samples, WaitSample{Wait: m(5), Censored: false})
		}
		samples = append(samples, WaitSample{Wait: 10 * time.Hour, Censored: true})
		got, ok := KaplanMeierMedian(samples)
		if !ok || got != m(5) {
			t.Fatalf("median with 1 forgotten 10h PR = %v, want 5m", got)
		}
	})

	t.Run("zero_completion_outage_registers_congestion", func(t *testing.T) {
		var samples []WaitSample
		for i := range 8 {
			samples = append(samples, WaitSample{Wait: m(25 + i*3), Censored: true})
		}
		// Ages: 25, 28, 31, 34, 37, 40, 43, 46 -> median 35m30s.
		got, ok := KaplanMeierMedian(samples)
		want := 35*time.Minute + 30*time.Second
		if !ok || got != want {
			t.Fatalf("0-completion outage median = %v, want %v", got, want)
		}
	})

	t.Run("zero_completion_with_single_outlier_stays_robust", func(t *testing.T) {
		samples := []WaitSample{
			{Wait: m(2), Censored: true},
			{Wait: m(2), Censored: true},
			{Wait: m(2), Censored: true},
			{Wait: m(2), Censored: true},
			{Wait: m(2), Censored: true},
			{Wait: m(2), Censored: true},
			{Wait: m(2), Censored: true},
			{Wait: 10 * time.Hour, Censored: true},
		}
		got, ok := KaplanMeierMedian(samples)
		if !ok || got != m(2) {
			t.Fatalf("0-completion outlier median = %v, want 2m", got)
		}
	})

	t.Run("majority_waiting_triggers_before_completion", func(t *testing.T) {
		var samples []WaitSample
		for range 4 {
			samples = append(samples, WaitSample{Wait: m(5), Censored: false})
		}
		for range 12 {
			samples = append(samples, WaitSample{Wait: m(30), Censored: true})
		}
		got, ok := KaplanMeierMedian(samples)
		if !ok || got != m(30) {
			t.Fatalf("majority-waiting median = %v, want 30m", got)
		}
	})

	t.Run("early_censoring_does_not_dilute_completed_median", func(t *testing.T) {
		var samples []WaitSample
		for range 10 {
			samples = append(samples, WaitSample{Wait: m(1), Censored: true})
		}
		for range 5 {
			samples = append(samples, WaitSample{Wait: m(5), Censored: false})
		}
		samples = append(samples, WaitSample{Wait: 10 * time.Hour, Censored: true})
		got, ok := KaplanMeierMedian(samples)
		if !ok || got != m(5) {
			t.Fatalf("early-censored median = %v, want 5m", got)
		}
	})

	t.Run("exact_half_hit_with_censored_tail", func(t *testing.T) {
		var samples []WaitSample
		for range 8 {
			samples = append(samples, WaitSample{Wait: m(5), Censored: false})
		}
		for range 8 {
			samples = append(samples, WaitSample{Wait: m(30), Censored: true})
		}
		got, ok := KaplanMeierMedian(samples)
		want := 17*time.Minute + 30*time.Second
		if !ok || got != want {
			t.Fatalf("exact-half median = %v, want %v", got, want)
		}
	})
}

func TestWilsonLowerBound(t *testing.T) {
	if got := WilsonLowerBound(0, 16, WilsonZ80); got != 0 {
		t.Fatalf("0/16 = %v, want 0", got)
	}
	if got := WilsonLowerBound(0, 0, WilsonZ80); got != 0 {
		t.Fatalf("0/0 = %v, want 0", got)
	}
	// 2/16 = 12.5% raw; 80% one-sided Wilson lower bound should be ~0.072 (below 10% fleet noise).
	low := WilsonLowerBound(2, 16, WilsonZ80)
	if low <= 0.05 || low >= 0.11 {
		t.Fatalf("WilsonLowerBound(2, 16, z80) = %.4f, expected in (0.05, 0.11)", low)
	}
	// 8/16 = 50% raw; 80% one-sided Wilson lower bound should be ~0.397.
	high := WilsonLowerBound(8, 16, WilsonZ80)
	if high <= 0.35 || high >= 0.45 {
		t.Fatalf("WilsonLowerBound(8, 16, z80) = %.4f, expected in (0.35, 0.45)", high)
	}
	if high <= low {
		t.Fatalf("expected monotonicity: high %.4f <= low %.4f", high, low)
	}
}

func TestBlockMinBaselineAndFreeze(t *testing.T) {
	b := NewBlockMinBaseline()
	if _, ok := b.Value(); ok {
		t.Fatal("empty baseline should return ok=false")
	}
	// Cold start: 16 samples of 10m close block 1 with median 10m.
	for range 16 {
		b.Observe(10*time.Minute, false)
	}
	got, ok := b.Value()
	if !ok || got != 10*time.Minute {
		t.Fatalf("block 1 baseline = %v (ok=%v), want 10m", got, ok)
	}

	// Block 2 with 6m lowers rolling min to 6m.
	for range 16 {
		b.Observe(6*time.Minute, false)
	}
	got, _ = b.Value()
	if got != 6*time.Minute {
		t.Fatalf("block 2 baseline = %v, want 6m", got)
	}

	// During active congestion, 200 slow 90m samples are frozen and CANNOT normalize baseline.
	for range 200 {
		b.Observe(90*time.Minute, true)
	}
	got, _ = b.Value()
	if got != 6*time.Minute {
		t.Fatalf("frozen baseline drifted to %v, want 6m", got)
	}

	// After 8 clean blocks of 12m, the old 6m block ages out cleanly.
	for range 8 * 16 {
		b.Observe(12*time.Minute, false)
	}
	got, _ = b.Value()
	if got != 12*time.Minute {
		t.Fatalf("post-eviction baseline = %v, want 12m", got)
	}
}

func TestPressureFromUtil(t *testing.T) {
	for _, alpha := range []float64{0.50, 0.75, 0.90} {
		if got := PressureFromUtil(0, alpha); math.Abs(got-(-1)) > 1e-9 {
			t.Errorf("PressureFromUtil(0, %.2f) = %v, want -1", alpha, got)
		}
		if got := PressureFromUtil(alpha, alpha); math.Abs(got) > 1e-9 {
			t.Errorf("PressureFromUtil(%.2f, %.2f) = %v, want 0", alpha, alpha, got)
		}
		if got := PressureFromUtil(1, alpha); math.Abs(got-1) > 1e-9 {
			t.Errorf("PressureFromUtil(1, %.2f) = %v, want 1", alpha, got)
		}
	}
}

func TestStalenessHorizonAndClassifyItem(t *testing.T) {
	st := NewState()
	// Zero history: no horizon, only ground-truth contradictions become zombie.
	if _, ok := st.StalenessHorizon("codex"); ok {
		t.Fatal("expected no horizon with zero history")
	}
	if cls := ClassifyItem(ItemObservation{Owner: "codex", EvidenceAgeBusy: 48 * time.Hour}, true, 0, false); cls != ClassActive {
		t.Fatalf("zero-history long age classified as %q, want active", cls)
	}
	if cls := ClassifyItem(ItemObservation{Owner: "codex", MergedPROpenBead: true}, true, 0, false); cls != ClassZombie {
		t.Fatalf("merged-PR-open-bead classified as %q, want zombie", cls)
	}
	if cls := ClassifyItem(ItemObservation{Owner: "user"}, true, time.Minute, true); cls != ClassExcluded {
		t.Fatalf("human user classified as %q, want excluded", cls)
	}
	if cls := ClassifyItem(ItemObservation{Owner: "codex", IsEpic: true}, true, time.Minute, true); cls != ClassExcluded {
		t.Fatalf("epic classified as %q, want excluded", cls)
	}
	if cls := ClassifyItem(ItemObservation{Owner: "codex", EvidenceAgeBusy: 10 * time.Hour}, false, 10*time.Minute, true); cls != ClassPaused {
		t.Fatalf("dark owner classified as %q, want paused (not zombie)", cls)
	}

	// Feed 16 gaps of 20m on claude, and 4 gaps of 2m on codex:
	// claude uses its own Q_95 (20m), codex (<16 gaps) falls back to pooled fleet prior!
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	claudeGaps := make([]time.Duration, 16)
	for i := range claudeGaps {
		claudeGaps[i] = 20 * time.Minute
	}
	codexGaps := []time.Duration{2 * time.Minute, 2 * time.Minute, 2 * time.Minute, 2 * time.Minute}
	st, _ = Step(st, Observation{
		At: t0,
		Seats: map[string]SeatObservation{
			"claude": {Live: true, EvidenceGaps: claudeGaps},
			"codex":  {Live: true, EvidenceGaps: codexGaps},
		},
	}, ProfileAggressive)

	hClaude, ok := st.StalenessHorizon("claude")
	if !ok || hClaude != 20*time.Minute {
		t.Fatalf("claude horizon = %v (ok=%v), want 20m", hClaude, ok)
	}
	hCodex, ok := st.StalenessHorizon("codex")
	if !ok || hCodex != 20*time.Minute {
		t.Fatalf("codex pooled-prior horizon = %v (ok=%v), want 20m", hCodex, ok)
	}

	// Once codex accumulates 16 gaps of 2m, its horizon switches to its own 2m!
	moreCodex := make([]time.Duration, 12)
	for i := range moreCodex {
		moreCodex[i] = 2 * time.Minute
	}
	st, _ = Step(st, Observation{
		At: t0.Add(time.Minute),
		Seats: map[string]SeatObservation{
			"claude": {Live: true},
			"codex":  {Live: true, EvidenceGaps: moreCodex},
		},
	}, ProfileAggressive)
	hCodex, ok = st.StalenessHorizon("codex")
	if !ok || hCodex != 2*time.Minute {
		t.Fatalf("codex own horizon = %v (ok=%v), want 2m", hCodex, ok)
	}

	// Check stale (>H) and zombie (>2H) thresholds.
	if cls := ClassifyItem(ItemObservation{Owner: "codex", EvidenceAgeBusy: 3 * time.Minute}, true, hCodex, true); cls != ClassStale {
		t.Fatalf("age 3m > H=2m classified as %q, want stale", cls)
	}
	if cls := ClassifyItem(ItemObservation{Owner: "codex", EvidenceAgeBusy: 5 * time.Minute}, true, hCodex, true); cls != ClassZombie {
		t.Fatalf("age 5m > 2H=4m classified as %q, want zombie", cls)
	}
}

func TestStateAndDecisionJSONRoundTrip(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	st := NewState()
	st, dec := Step(st, Observation{
		At: t0,
		Seats: map[string]SeatObservation{
			"claude": {Live: true, ConfirmedWorkers: 3, Active: 2},
			"codex":  {Live: true, ConfirmedWorkers: 2, Active: 1},
		},
		WaitCompletions: []WaitCompletion{
			{ID: "w1", Kind: WaitReview, Wait: 9 * time.Minute, At: t0},
		},
	}, ProfileAggressive)

	// Ssthresh is 0 (+Inf slow-start) and must marshal cleanly to JSON.
	rawState, err := MarshalState(st)
	if err != nil {
		t.Fatalf("MarshalState: %v", err)
	}
	gotState, err := UnmarshalState(rawState)
	if err != nil {
		t.Fatalf("UnmarshalState: %v", err)
	}
	rawState2, err := MarshalState(gotState)
	if err != nil {
		t.Fatalf("MarshalState second pass: %v", err)
	}
	if !bytes.Equal(rawState, rawState2) {
		t.Fatalf("state round-trip mismatch:\n%s\nvs\n%s", rawState, rawState2)
	}

	rawDec, err := MarshalDecision(dec)
	if err != nil {
		t.Fatalf("MarshalDecision: %v", err)
	}
	gotDec, err := UnmarshalDecision(rawDec)
	if err != nil {
		t.Fatalf("UnmarshalDecision: %v", err)
	}
	if gotDec.Board.Target != dec.Board.Target || gotDec.Profile != ProfileAggressive {
		t.Fatalf("decision round-trip mismatch: %+v vs %+v", gotDec, dec)
	}

	if _, err := UnmarshalState([]byte(`{"version":999}`)); err == nil {
		t.Fatal("expected error for unsupported state version")
	}
	if _, err := UnmarshalDecision([]byte(`{"version":999}`)); err == nil {
		t.Fatal("expected error for unsupported decision version")
	}
}

func TestAdmitMatrixAndExplain(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	// Build a congested board decision with review wait 42m vs baseline 9m.
	st := NewState()
	var waits []WaitCompletion
	for i := range 16 {
		waits = append(waits, WaitCompletion{
			ID:   "base-" + string(rune('a'+i)),
			Kind: WaitReview,
			Wait: 9 * time.Minute,
			At:   t0,
		})
	}
	st, _ = Step(st, Observation{
		At: t0,
		Seats: map[string]SeatObservation{
			"claude": {Live: true, ConfirmedWorkers: 4, Active: 3, CountedTaskIDs: []string{"t-1", "t-2", "t-3"}},
			"codex":  {Live: true, ConfirmedWorkers: 4, Active: 1, CountedTaskIDs: []string{"t-4"}},
		},
		BoardWaiting:    4,
		BoardTaskIDs:    []string{"t-1", "t-2", "t-3", "t-4", "pr-10", "pr-11", "pr-12", "pr-13"},
		WaitCompletions: waits,
	}, ProfileAggressive)

	// Now 12 PRs sit waiting in review at 42m -> KM median = 42m vs 9m baseline (u=0.79 > 0.75).
	// Step 1 arms CoDel HotSince; Step 2 (+9m = one baseline interval) confirms standing congestion.
	activeWaits := make([]ActiveWait, 12)
	for i := range activeWaits {
		activeWaits[i] = ActiveWait{
			ID:   "PR-" + string(rune('A'+i)),
			Kind: WaitReview,
			Age:  42 * time.Minute,
		}
	}
	congestedObs := Observation{
		At: t0.Add(2 * time.Minute),
		Seats: map[string]SeatObservation{
			"claude": {Live: true, Active: 3, CountedTaskIDs: []string{"t-1", "t-2", "t-3"}},
			"codex":  {Live: true, Active: 1, CountedTaskIDs: []string{"t-4"}},
		},
		BoardWaiting: 4,
		BoardTaskIDs: []string{"t-1", "t-2", "t-3", "t-4", "PR-A", "PR-B"},
		ActiveWaits:  activeWaits,
	}
	st, _ = Step(st, congestedObs, ProfileAggressive)
	congestedObs.At = t0.Add(11 * time.Minute) // +9m busy = B_review -> persistent!
	_, dec := Step(st, congestedObs, ProfileAggressive)

	// 1. Drain work is ALWAYS admitted even when board is congested.
	for _, kind := range []WorkKind{WorkReview, WorkMerge, WorkRework, WorkUnblock} {
		v := Admit(dec, AdmissionRequest{Seat: "claude", Kind: kind, Now: dec.At})
		if !v.Allowed || v.Outcome != AdmitDrain {
			t.Errorf("drain kind %s refused: %+v", kind, v)
		}
	}

	// 2. Urgent P0 is ALWAYS admitted.
	vUrgent := Admit(dec, AdmissionRequest{Seat: "claude", Kind: WorkBuild, Urgent: true, Now: dec.At})
	if !vUrgent.Allowed || vUrgent.Outcome != AdmitUrgent {
		t.Fatalf("urgent P0 refused: %+v", vUrgent)
	}

	// 3. Forced override is admitted, audited, and earns NO ack.
	vForced := Admit(dec, AdmissionRequest{Seat: "claude", Kind: WorkBuild, ForceReason: "hotfix outage", Now: dec.At})
	if !vForced.Allowed || vForced.Outcome != AdmitForced || vForced.EarnsAck {
		t.Fatalf("forced override unexpected: %+v", vForced)
	}

	// 4. Missing or stale decision fails open with AdmitColdStart (zero-board guarantee).
	vMissing := Admit(Decision{}, AdmissionRequest{Seat: "claude", Kind: WorkBuild, Now: t0})
	if !vMissing.Allowed || vMissing.Outcome != AdmitColdStart {
		t.Fatalf("missing decision did not cold-start admit: %+v", vMissing)
	}
	vStale := Admit(dec, AdmissionRequest{Seat: "claude", Kind: WorkBuild, Now: dec.At.Add(10 * time.Minute), MaxDecisionAge: 2 * time.Minute})
	if !vStale.Allowed || vStale.Outcome != AdmitColdStart {
		t.Fatalf("stale decision did not cold-start admit: %+v", vStale)
	}

	// 5. Ordinary build is held on board congestion with hand-verifiable refusal text.
	vHold := Admit(dec, AdmissionRequest{Seat: "codex", Kind: WorkBuild, Now: dec.At, MaxDecisionAge: 5 * time.Minute})
	if vHold.Allowed || vHold.Outcome != AdmitHold || vHold.BlockingScope != "board" {
		t.Fatalf("expected board hold, got: %+v", vHold)
	}
	for _, wantSub := range []string{"review_wait", "42m", "9m", "alpha=0.75", "PR-A", "drain review queue"} {
		if !strings.Contains(vHold.Reason, wantSub) {
			t.Errorf("refusal missing %q:\n%s", wantSub, vHold.Reason)
		}
	}

	boardLine := FormatBoardLine(dec)
	if !strings.Contains(boardLine, "congested") || !strings.Contains(boardLine, "review_wait") {
		t.Errorf("board line missing congestion details: %s", boardLine)
	}

	// 6. Seat-level hold (board open, seat full) names the peer seat with most headroom.
	_, decSeatFull := Step(NewState(), Observation{
		At: t0,
		Seats: map[string]SeatObservation{
			"claude": {Live: true, ConfirmedWorkers: 2, Active: 2, CountedTaskIDs: []string{"b-1", "b-2"}},
			"agy":    {Live: true, ConfirmedWorkers: 5, Active: 1, CountedTaskIDs: []string{"b-3"}},
		},
	}, ProfileAggressive)
	vSeatHold := Admit(decSeatFull, AdmissionRequest{Seat: "claude", Kind: WorkBuild, Now: t0})
	if vSeatHold.Allowed || vSeatHold.BlockingScope != "seat:claude" || vSeatHold.SuggestedSeat != "agy" || vSeatHold.SuggestedSeatSlots != 4 {
		t.Fatalf("expected seat hold suggesting agy (+4), got: %+v", vSeatHold)
	}
	if !strings.Contains(vSeatHold.Reason, "agy (4 open)") || !strings.Contains(vSeatHold.Reason, "b-1, b-2") {
		t.Errorf("seat refusal missing headroom suggestion or counted tasks: %s", vSeatHold.Reason)
	}

	// 7. Quota-exhausted seat is held even when Active == 0.
	_, decExhausted := Step(NewState(), Observation{
		At: t0,
		Seats: map[string]SeatObservation{
			"codex": {
				Live:             true,
				ConfirmedWorkers: 2,
				Active:           0,
				Quota:            &QuotaObservation{Used: 100, Cap: 100, BurnPerSec: 1, ResetIn: time.Hour, WindowName: "5h"},
			},
			"claude": {Live: true, ConfirmedWorkers: 2, Active: 0},
		},
	}, ProfileAggressive)
	vExhaust := Admit(decExhausted, AdmissionRequest{Seat: "codex", Kind: WorkBuild, Now: t0})
	if vExhaust.Allowed || vExhaust.BlockingScope != "seat:codex" || !strings.Contains(vExhaust.Reason, "exhausted") {
		t.Fatalf("expected exhausted quota hold, got: %+v", vExhaust)
	}
}

func TestExternalPressureAndReworkSignals(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	st := NewState()

	// Seed 20 clean fleet submissions on peer seat so fleet bounce baseline r_0 is low.
	var cleanRework []ReworkEvent
	for i := range 20 {
		cleanRework = append(cleanRework, ReworkEvent{
			ID:      "clean-" + string(rune('a'+i)),
			Seat:    "claude",
			Bounced: false,
			At:      t0,
		})
	}
	// Seed 8/10 bounces on codex -> 80% Wilson lower bound >> fleet r_0.
	for i := range 10 {
		cleanRework = append(cleanRework, ReworkEvent{
			ID:      "codex-" + string(rune('a'+i)),
			Seat:    "codex",
			Bounced: i < 8,
			At:      t0,
		})
	}

	// Expired external pressure must be neutral (-1), while active high external pressure triggers congestion.
	st, dec := Step(st, Observation{
		At: t0,
		Seats: map[string]SeatObservation{
			"claude": {
				Live:             true,
				ConfirmedWorkers: 4,
				Active:           4,
				External:         &ExternalPressure{Value: 0.99, ValidUntil: t0.Add(-time.Second), Label: "stale-gpu"},
			},
			"codex": {
				Live:             true,
				ConfirmedWorkers: 4,
				Active:           4,
			},
		},
		Rework: cleanRework,
		ExternalBoard: &ExternalPressure{
			Value:      0.90,
			ValidUntil: t0.Add(time.Minute),
			Label:      "inference-ttft",
		},
	}, ProfileAggressive)

	if dec.Seats["claude"].X > 0 {
		t.Fatalf("expired external pressure should be neutral, got X=%.2f", dec.Seats["claude"].X)
	}
	if dec.Seats["codex"].Bottleneck.Signal != SignalRework || dec.Seats["codex"].X <= 0 {
		t.Fatalf("expected rework bottleneck on codex, got: %+v", dec.Seats["codex"].Bottleneck)
	}
	if dec.Board.Bottleneck.Signal != SignalExternal || dec.Board.X <= 0 {
		t.Fatalf("expected external board bottleneck, got: %+v", dec.Board.Bottleneck)
	}
	if st.Seats["codex"].Limiter.W >= 4 {
		t.Fatalf("expected rework congestion to cut codex W below 4, got %.2f", st.Seats["codex"].Limiter.W)
	}
}

func TestCoDelPersistenceTransientVsStanding(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	st := NewState()
	var baseWaits []WaitCompletion
	for i := range 16 {
		baseWaits = append(baseWaits, WaitCompletion{
			ID:   "b-" + string(rune('a'+i)),
			Kind: WaitReview,
			Wait: 10 * time.Minute,
			At:   t0,
		})
	}
	seats := map[string]SeatObservation{
		"claude": {Live: true, ConfirmedWorkers: 4, Active: 4},
		"codex":  {Live: true, ConfirmedWorkers: 4, Active: 4},
	}
	st, _ = Step(st, Observation{At: t0, Seats: seats, WaitCompletions: baseWaits}, ProfileAggressive)

	// Burst of 12 waiting PRs at 50m (u=0.80 > 0.75) lasts only 5m (< B=10m):
	// must warm (x=0, no cut), then clear when queue empties.
	burst := make([]ActiveWait, 12)
	for i := range burst {
		burst[i] = ActiveWait{ID: "PR-" + string(rune('a'+i)), Kind: WaitReview, Age: 50 * time.Minute}
	}
	st, dWarm1 := Step(st, Observation{At: t0.Add(time.Minute), Seats: seats, ActiveWaits: burst}, ProfileAggressive)
	if !st.BoardPersist[string(SignalReviewWait)].Hot || dWarm1.Board.X != 0 || !st.Board.Unconstrained {
		t.Fatalf("expected warming burst (Hot=true, X=0, unconstrained), got Hot=%v X=%.2f unconstrained=%v",
			st.BoardPersist[string(SignalReviewWait)].Hot, dWarm1.Board.X, st.Board.Unconstrained)
	}
	st, dWarm2 := Step(st, Observation{At: t0.Add(6 * time.Minute), Seats: seats, ActiveWaits: burst}, ProfileAggressive)
	if dWarm2.Board.X != 0 || !st.Board.Unconstrained {
		t.Fatalf("5m burst (< 10m baseline) should not cut yet, got X=%.2f unconstrained=%v", dWarm2.Board.X, st.Board.Unconstrained)
	}

	// Queue empties -> HotSince resets cleanly with zero cuts!
	st, _ = Step(st, Observation{At: t0.Add(8 * time.Minute), Seats: seats}, ProfileAggressive)
	if st.BoardPersist[string(SignalReviewWait)].Hot || !st.Board.Unconstrained {
		t.Fatalf("expected Hot to clear when queue emptied, got %+v", st.BoardPersist[string(SignalReviewWait)])
	}

	// Now a standing queue persists across 10m (>= B=10m) AND survives JSON persistence round-trip.
	st, _ = Step(st, Observation{At: t0.Add(10 * time.Minute), Seats: seats, ActiveWaits: burst}, ProfileAggressive)
	raw, err := MarshalState(st)
	if err != nil {
		t.Fatalf("MarshalState: %v", err)
	}
	st, err = UnmarshalState(raw)
	if err != nil {
		t.Fatalf("UnmarshalState: %v", err)
	}
	st, dStand := Step(st, Observation{At: t0.Add(20 * time.Minute), Seats: seats, ActiveWaits: burst}, ProfileAggressive)
	if dStand.Board.X <= 0 || st.Board.Unconstrained {
		t.Fatalf("standing queue persisted >= B=10m should fire cut, got X=%.2f unconstrained=%v", dStand.Board.X, st.Board.Unconstrained)
	}
}

func TestAtomicPublishConcurrentReadRace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	decPath := filepath.Join(dir, "wip-decision.json")
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// 4 concurrent dispatch readers reading the atomic file and calling Admit.
	for r := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			seat := "claude"
			if id%2 == 1 {
				seat = "codex"
			}
			for {
				select {
				case <-stop:
					return
				default:
				}
				data, err := os.ReadFile(decPath)
				if err != nil {
					// Missing file falls back to cold-start admit.
					v := Admit(Decision{}, AdmissionRequest{Seat: seat, Kind: WorkBuild, Now: t0})
					if !v.Allowed {
						t.Errorf("cold-start admit failed: %+v", v)
					}
					continue
				}
				dec, err := UnmarshalDecision(data)
				if err != nil {
					t.Errorf("corrupt decision read during atomic publish: %v", err)
					return
				}
				_ = Admit(dec, AdmissionRequest{Seat: seat, Kind: WorkBuild, Now: dec.At})
			}
		}(r)
	}

	// Publisher runs 100 steps and atomically renames wip-decision.json.
	st := NewState()
	for step := range 100 {
		var dec Decision
		st, dec = Step(st, Observation{
			At: t0.Add(time.Duration(step) * time.Minute),
			Seats: map[string]SeatObservation{
				"claude": {Live: true, ConfirmedWorkers: 4, Active: step % 5},
				"codex":  {Live: true, ConfirmedWorkers: 2, Active: step % 3},
			},
		}, ProfileAggressive)
		data, err := MarshalDecision(dec)
		if err != nil {
			t.Fatalf("MarshalDecision: %v", err)
		}
		tmp := filepath.Join(dir, "wip-decision.json.tmp")
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			t.Fatalf("write tmp: %v", err)
		}
		if err := os.Rename(tmp, decPath); err != nil {
			t.Fatalf("rename: %v", err)
		}
	}

	close(stop)
	wg.Wait()
}

func TestParseExternalPressureAndOverlay(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 19, 0, 30, 0, time.UTC)

	// Valid multi-signal payload chooses max/argmax and clamps to [0, 1].
	validJSON := []byte(`{
		"version": 1,
		"updated_at": "2026-12-29T19:00:00Z",
		"ttl_s": 60,
		"signals": [
			{"name": "memory_headroom", "pressure": 0.42, "detail": "free=48GB"},
			{"name": "compute_queue", "pressure": 1.25, "detail": "queue=5 ratio=2.40"}
		]
	}`)
	ext, ok := ParseExternalPressure(validJSON, now)
	if !ok || ext == nil {
		t.Fatalf("ParseExternalPressure valid payload returned ok=%v ext=%+v", ok, ext)
	}
	if ext.Label != "compute_queue" || ext.Value != 1.0 || ext.Detail != "queue=5 ratio=2.40" {
		t.Fatalf("unexpected parsed external pressure: %+v", ext)
	}

	// Strict fail-open negative cases: invalid JSON, bad version, expired TTL, bad TTL, empty signals.
	failCases := []struct {
		name string
		raw  string
	}{
		{"invalid_json", `{not-json`},
		{"unsupported_version", `{"version":2,"updated_at":"2026-12-29T19:00:00Z","ttl_s":60,"signals":[{"name":"q","pressure":0.9}]}`},
		{"expired_ttl", `{"version":1,"updated_at":"2026-12-29T18:58:00Z","ttl_s":60,"signals":[{"name":"q","pressure":0.9}]}`},
		{"non_positive_ttl", `{"version":1,"updated_at":"2026-12-29T19:00:00Z","ttl_s":0,"signals":[{"name":"q","pressure":0.9}]}`},
		{"missing_timestamp", `{"version":1,"ttl_s":60,"signals":[{"name":"q","pressure":0.9}]}`},
		{"empty_signals", `{"version":1,"updated_at":"2026-12-29T19:00:00Z","ttl_s":60,"signals":[]}`},
	}
	for _, tc := range failCases {
		if got, ok := ParseExternalPressure([]byte(tc.raw), now); ok || got != nil {
			t.Errorf("%s: expected strict fail-open (nil, false), got (%+v, %v)", tc.name, got, ok)
		}
	}

	// ApplyExternalOverlay reduces board target and surfaces bottleneck=external:<name>.
	dec := Decision{
		Version: StateVersion,
		At:      now.Add(-45 * time.Second),
		Profile: ProfileAggressive,
		Alpha:   0.75,
		Board:   Scope{Active: 3, Target: 4, Headroom: 1, X: -1, Live: true},
		Seats:   map[string]Scope{"claude": {Active: 1, Target: 3, Headroom: 2, X: -1, Live: true}},
	}
	ApplyExternalOverlay(&dec, ext, now)
	if dec.Board.Bottleneck.Signal != SignalExternal || dec.Board.Bottleneck.SubSignal != "compute_queue" {
		t.Fatalf("expected external:compute_queue bottleneck, got %+v", dec.Board.Bottleneck)
	}
	if !strings.Contains(dec.Board.Bottleneck.Detail, "external:compute_queue") || !strings.Contains(dec.Board.Bottleneck.Detail, "queue=5 ratio=2.40") {
		t.Fatalf("unexpected external bottleneck detail: %q", dec.Board.Bottleneck.Detail)
	}
	if dec.Board.Target != 3 {
		t.Fatalf("expected board target 4 -> 3 under p=1.0 alpha=0.75, got %d", dec.Board.Target)
	}
	v := Admit(dec, AdmissionRequest{Seat: "claude", Kind: WorkBuild, Now: now})
	if v.Allowed || !strings.Contains(v.Reason, "bottleneck=external:compute_queue") {
		t.Fatalf("expected refusal naming external:compute_queue, got %+v", v)
	}

	// Cold-start decision (At zero) must never be modified by overlay.
	cold := Decision{}
	ApplyExternalOverlay(&cold, ext, now)
	if cold.Board.Target != 0 || cold.Board.Bottleneck.Signal != SignalNone {
		t.Fatalf("overlay must not alter cold-start decision: %+v", cold)
	}
}

func TestReworkSingleSeatAndSingleBounceImmunity(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	// 1 bounce out of 5 completed tasks must NEVER trigger a false cut.
	st := NewState()
	oneBounce := []ReworkEvent{
		{ID: "r1", Seat: "codex", Bounced: true, At: t0},
		{ID: "r2", Seat: "codex", Bounced: false, At: t0.Add(time.Minute)},
		{ID: "r3", Seat: "codex", Bounced: false, At: t0.Add(2 * time.Minute)},
		{ID: "r4", Seat: "codex", Bounced: false, At: t0.Add(3 * time.Minute)},
		{ID: "r5", Seat: "codex", Bounced: false, At: t0.Add(4 * time.Minute)},
	}
	st, dec1 := Step(st, Observation{
		At:     t0.Add(5 * time.Minute),
		Seats:  map[string]SeatObservation{"codex": {Live: true, ConfirmedWorkers: 4, Active: 3}},
		Rework: oneBounce,
	}, ProfileAggressive)
	if dec1.Seats["codex"].X > 0 || dec1.Seats["codex"].Target < 4 {
		t.Fatalf("single bounce triggered false rework cut: %+v", dec1.Seats["codex"])
	}

	// Sustained rework spiral (4/6 bounced on a 1-seat fleet) MUST trigger SignalRework and cut W_s.
	spiral := []ReworkEvent{
		{ID: "s1", Seat: "codex", Bounced: true, At: t0.Add(6 * time.Minute)},
		{ID: "s2", Seat: "codex", Bounced: true, At: t0.Add(7 * time.Minute)},
		{ID: "s3", Seat: "codex", Bounced: true, At: t0.Add(8 * time.Minute)},
		{ID: "s4", Seat: "codex", Bounced: true, At: t0.Add(9 * time.Minute)},
		{ID: "s5", Seat: "codex", Bounced: false, At: t0.Add(10 * time.Minute)},
		{ID: "s6", Seat: "codex", Bounced: true, At: t0.Add(11 * time.Minute)},
	}
	_, dec2 := Step(st, Observation{
		At:     t0.Add(12 * time.Minute),
		Seats:  map[string]SeatObservation{"codex": {Live: true, ConfirmedWorkers: 4, Active: 3}},
		Rework: spiral,
	}, ProfileAggressive)
	sc := dec2.Seats["codex"]
	if sc.Bottleneck.Signal != SignalRework || sc.X <= 0 {
		t.Fatalf("expected rework bottleneck on single-seat spiral, got bottleneck=%+v X=%.2f", sc.Bottleneck, sc.X)
	}
	if sc.Target >= 4 {
		t.Fatalf("expected W_s cut below 4 under rework spiral, got target=%d (W=%.2f)", sc.Target, sc.W)
	}
}
