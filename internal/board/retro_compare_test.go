package board

import (
	"testing"
	"time"
)

func retroComparisonFixture() (Snapshot, time.Time, time.Time) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	window := 14 * 24 * time.Hour
	currentStart, previousStart := now.Add(-window), now.Add(-2*window)
	previous := []Message{
		requestMessage("old-todo", "todo", "old-todo", "alice", []string{"bob"}, "s1", previousStart),
		requestMessage("old-reply", "status", "old-todo", "bob", []string{"alice"}, "s1", previousStart.Add(5*time.Minute), "old-todo"),
		requestMessage("old-correction", "status", "old-todo", "alice", []string{"bob"}, "s1", previousStart.Add(10*time.Minute), "old-todo", "old-reply"),
		requestMessage("old-done", "status", "old-todo", "bob", []string{"alice"}, "s1", currentStart.Add(20*time.Minute), "old-todo", "old-reply", "old-correction"),
		requestMessage("old-open", "todo", "old-open", "alice", []string{"bob"}, "s1", previousStart.Add(time.Hour)),
	}
	previous[3].Labels = []string{"done"}
	current := []Message{
		requestMessage("new-todo", "todo", "new-todo", "alice", []string{"bob"}, "s1", currentStart),
		requestMessage("new-reply", "status", "new-todo", "bob", []string{"alice"}, "s1", currentStart.Add(5*time.Minute), "new-todo"),
		requestMessage("new-correction", "status", "new-todo", "alice", []string{"bob"}, "s1", currentStart.Add(10*time.Minute), "new-todo", "new-reply"),
		requestMessage("new-followup", "status", "new-todo", "alice", []string{"alice"}, "s1", currentStart.Add(20*time.Minute), "new-todo"),
		requestMessage("new-done", "status", "new-todo", "bob", []string{"alice"}, "s1", currentStart.Add(30*time.Minute), "new-todo", "new-reply", "new-correction"),
		requestMessage("carol-open", "todo", "carol-open", "alice", []string{"carol"}, "s1", currentStart.Add(time.Minute)),
		requestMessage("future", "todo", "future", "alice", []string{"bob"}, "s1", now),
	}
	current[3].Labels = []string{"follow-up"}
	current[4].Labels = []string{"done"}
	snapshot := requestSnapshot(append(previous, current...)...)
	snapshot.HistoryBaseline = previousStart
	return snapshot, currentStart, now
}

func retroDeltaSeat(t *testing.T, comparison RetroComparison, handle string) RetroSeatDelta {
	t.Helper()
	for _, seat := range comparison.Seats {
		if seat.Handle == handle {
			return seat
		}
	}
	t.Fatalf("no delta for %s: %+v", handle, comparison.Seats)
	return RetroSeatDelta{}
}

func requireRetroDelta(t *testing.T, seat RetroSeatDelta, name string, want float64) {
	t.Helper()
	value := seat.Deltas[name]
	if value == nil || *value != want {
		t.Fatalf("%s/%s delta = %v, want %v", seat.Handle, name, value, want)
	}
}

func TestRetroCompareKeepsCohortBoundaries(t *testing.T) {
	snapshot, since, now := retroComparisonFixture()
	comparison := snapshot.RetroComparison(since, now, DefaultConfig())
	if comparison.Current.Retro == nil || comparison.Previous.Retro == nil {
		t.Fatalf("complete cohort lacks measurements: current=%+v previous=%+v", comparison.Current, comparison.Previous)
	}
	if comparison.Current.Retro.Requests != 2 || comparison.Previous.Retro.Requests != 2 {
		t.Fatalf("opening-cohort counts: current=%d previous=%d, want 2 and 2", comparison.Current.Retro.Requests, comparison.Previous.Retro.Requests)
	}
	if !comparison.Current.Covered || !comparison.Previous.Covered || !comparison.Current.Until.Equal(now) || !comparison.Previous.Until.Equal(since) || !comparison.Current.Since.Equal(since) || !comparison.Previous.Since.Equal(since.Add(-14*24*time.Hour)) {
		t.Fatalf("window bounds/coverage = %+v", comparison)
	}
	bob := retroDeltaSeat(t, comparison, "bob")
	if bob.Presence != "both" {
		t.Fatalf("seat in both windows marked absent: %+v", bob)
	}
	lateCompletion := since.Add(20 * time.Minute).Sub(snapshot.HistoryBaseline)
	for name, want := range map[string]float64{"requests": -1, "open": -1, "follow_ups": 1, "rework_rounds": 0, "rework_rounds_max": 0, "first_reply_median_seconds": 0, "first_reply_max_seconds": 0, "done_median_seconds": (30*time.Minute - lateCompletion).Seconds(), "done_max_seconds": (30*time.Minute - lateCompletion).Seconds()} {
		requireRetroDelta(t, bob, name, want)
	}
	carol := retroDeltaSeat(t, comparison, "carol")
	if len(carol.Deltas) != len(retroDeltaFields) {
		t.Fatalf("new seat omitted explicit null delta fields: %+v", carol.Deltas)
	}
	if carol.Presence != "new" || carol.Deltas["requests"] != nil || carol.Deltas["first_reply_median_seconds"] != nil {
		t.Fatalf("new seat borrowed zero metrics: %+v", carol)
	}
}

func TestRetroCompareOwnerWaitStaysInsideEachWindow(t *testing.T) {
	snapshot, since, now := retroComparisonFixture()
	question := requestMessage("old-owner-question", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", since.Add(-time.Hour))
	snapshot.Messages[question.Key] = question
	for _, tc := range []struct {
		name, maxAge       string
		current            float64
		waiting, oldestNow int
	}{
		{name: "expired before publication", maxAge: "14d", current: 335 * 3600},
		{name: "waiting at publication", maxAge: "0", current: 336 * 3600, waiting: 1, oldestNow: 337 * 3600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.ObligationMaxAge = tc.maxAge
			comparison := snapshot.RetroComparison(since, now, cfg)
			previous := comparison.Previous.Retro.OwnerWait
			if previous == nil || previous.Items != 1 || previous.Seconds != 3600 || previous.WaitingNow != 0 || previous.OldestNowSeconds != 0 {
				t.Fatalf("previous owner wait = %+v, want 1 h in one item, nothing waiting now", previous)
			}
			current := comparison.Current.Retro.OwnerWait
			if current == nil || current.Items != 1 || current.Seconds != tc.current || current.WaitingNow != tc.waiting || current.OldestNowSeconds != float64(tc.oldestNow) {
				t.Fatalf("current owner wait = %+v, want %.0fs, waiting=%d, oldest=%d seconds", current, tc.current, tc.waiting, tc.oldestNow)
			}
		})
	}
}

func TestRetroSeatLabelPreservesBaseRoot(t *testing.T) {
	if got := retroSeatLabel("", "bob", false); got != "/bob" {
		t.Fatalf("base-root seat label = %q, want legacy /bob", got)
	}
}

func TestRetroCompareDoesNotSubstituteZeroForUnpresentSeat(t *testing.T) {
	snapshot, since, now := retroComparisonFixture()
	for key, message := range snapshot.Messages {
		at, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil {
			t.Fatal(err)
		}
		if !at.Before(since) {
			delete(snapshot.Messages, key)
		}
	}
	comparison := snapshot.RetroComparison(since, now, DefaultConfig())
	bob := retroDeltaSeat(t, comparison, "bob")
	if bob.Presence != "gone" {
		t.Fatalf("missing current seat is not marked gone: %+v", bob)
	}
	for name, delta := range bob.Deltas {
		if delta != nil {
			t.Errorf("gone seat got %s = %v instead of null", name, delta)
		}
	}
	if comparison.Current.Retro == nil || comparison.Current.Retro.Requests != 0 {
		t.Errorf("a complete empty current window must be a real zero: %+v", comparison.Current)
	}
}

func pruneRetroOldOpen(t *testing.T, snapshot *Snapshot) {
	t.Helper()
	for key, message := range snapshot.Messages {
		if message.ID == "old-open" {
			delete(snapshot.Messages, key)
			return
		}
	}
	t.Fatal("fixture lacks the previous-cohort request")
}

func TestRetroCompareWithholdsUnknownHistory(t *testing.T) {
	for _, tc := range []struct {
		name         string
		wantCode     string
		currentKnown bool
		change       func(*Snapshot)
	}{
		{name: "no history", wantCode: "history_unavailable", change: func(s *Snapshot) { s.Input.Results = nil }},
		{name: "partial history", wantCode: "history_incomplete", change: func(s *Snapshot) {
			for i := range s.Input.Results {
				if s.Input.Results[i].Name == "amq-history" {
					s.Input.Results[i].Result.Coverage.Truncated = 1
				}
			}
		}},
		{name: "pruned floor", wantCode: "history_pruned", currentKnown: true, change: func(s *Snapshot) {
			pruneRetroOldOpen(t, s)
			s.PrunedBefore = s.HistoryBaseline.Add(time.Hour)
		}},
		{name: "pruned id", wantCode: "history_pruned", currentKnown: true, change: func(s *Snapshot) {
			pruneRetroOldOpen(t, s)
			s.PrunedIDs = map[string]time.Time{"old-open": s.HistoryBaseline.Add(time.Hour)}
		}},
		{name: "pruned id at current start", wantCode: "history_pruned", change: func(s *Snapshot) {
			pruneRetroOldOpen(t, s)
			s.PrunedIDs = map[string]time.Time{"old-open": s.HistoryBaseline.Add(14 * 24 * time.Hour)}
		}},
		{name: "unknown baseline", wantCode: "history_baseline_unknown", change: func(s *Snapshot) { s.HistoryBaseline = time.Time{} }},
		{name: "history starts after previous window", wantCode: "history_before_baseline", currentKnown: true, change: func(s *Snapshot) {
			s.HistoryBaseline = s.HistoryBaseline.Add(time.Second)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, since, now := retroComparisonFixture()
			tc.change(&snapshot)
			comparison := snapshot.RetroComparison(since, now, DefaultConfig())
			if comparison.Previous.UnknownCode != tc.wantCode || comparison.Previous.Covered || comparison.Previous.Retro != nil {
				t.Fatalf("unknown previous window = %+v, want %s", comparison.Previous, tc.wantCode)
			}
			if tc.currentKnown && (comparison.Current.UnknownCode != "" || comparison.Current.Retro == nil || !comparison.Current.Covered) {
				t.Fatalf("known current window was withheld: %+v", comparison.Current)
			}
			if !tc.currentKnown && comparison.Current.UnknownCode != tc.wantCode {
				t.Fatalf("unknown current window = %+v, want %s", comparison.Current, tc.wantCode)
			}
			if comparison.Seats != nil {
				t.Fatalf("unreadable history produced deltas: %+v", comparison.Seats)
			}
		})
	}
}

func TestRetroCompareMissingSamplesKeepsCountDeltas(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	window := 14 * 24 * time.Hour
	since, previousStart := now.Add(-window), now.Add(-2*window)
	snapshot := requestSnapshot(
		requestMessage("old-unanswered", "todo", "old-unanswered", "alice", []string{"bob"}, "s1", previousStart),
		requestMessage("new-unanswered", "todo", "new-unanswered", "alice", []string{"bob"}, "s1", since),
	)
	snapshot.HistoryBaseline = previousStart
	comparison := snapshot.RetroComparison(since, now, DefaultConfig())
	seat := retroDeltaSeat(t, comparison, "bob")
	requireRetroDelta(t, seat, "requests", 0)
	requireRetroDelta(t, seat, "open", 0)
	for _, name := range []string{"first_reply_median_seconds", "first_reply_max_seconds", "done_median_seconds", "done_max_seconds"} {
		if seat.Deltas[name] != nil {
			t.Errorf("%s = %v without samples, want null", name, seat.Deltas[name])
		}
	}
}
