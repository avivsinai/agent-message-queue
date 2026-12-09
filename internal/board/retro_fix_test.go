package board

import (
	"strings"
	"testing"
	"time"
)

func closedRequestAt(opened, closed time.Time) (Message, Message) {
	todo := requestMessage("todo", "todo", "work", "alice", []string{"bob"}, "s1", opened)
	done := requestMessage("done", "status", "work", "bob", []string{"alice"}, "s1", closed, todo.ID)
	done.Labels = []string{"done"}
	return todo, done
}

func TestRetroFixClosedUsesCompleteFollowingWindow(t *testing.T) {
	now := requestNow
	todo, done := closedRequestAt(now.Add(-time.Hour), now.Add(-30*time.Minute))
	baselineState := requestSnapshot(todo, done)
	baselineState.HistoryBaseline = now.Add(-2 * time.Hour)
	baseline, err := baselineState.NewRetroFixBaseline("closed", "", 2, time.Hour, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if baseline.Baseline != 1 || !baseline.Started.Equal(now) {
		t.Fatalf("baseline = %+v", baseline)
	}
	if got, err := baselineState.VerifyRetroFix(baseline, DefaultConfig(), now.Add(90*time.Minute)); err != nil || got.UnknownCode != "incomplete_window" {
		t.Fatalf("partial window = %+v, %v", got, err)
	}
	context := newRetroFixContext(baseline)
	roundTrip, err := parseRetroFixContext(context)
	if err != nil || roundTrip.Baseline != 1 || roundTrip.Period != time.Hour || context["event"] != RetroFixEvent {
		t.Fatalf("flat task context = %#v, %+v, %v", context, roundTrip, err)
	}
	opened, closed := closedRequestAt(now.Add(time.Hour), now.Add(90*time.Minute))
	next := requestSnapshot(opened, closed)
	next.HistoryBaseline = now.Add(-2 * time.Hour)
	if got, err := next.VerifyRetroFix(baseline, DefaultConfig(), now.Add(2*time.Hour)); err != nil || got.UnknownCode != "" || got.Verified || got.Value != 1 {
		t.Fatalf("complete next window = %+v, %v", got, err)
	}
	baseline.Target = 1
	if got, _ := next.VerifyRetroFix(baseline, DefaultConfig(), now.Add(2*time.Hour)); !got.Verified {
		t.Fatalf("closed target did not verify = %+v", got)
	}
}

func TestRetroFixSeatBoundaryAndDirection(t *testing.T) {
	now := requestNow
	todo, done := closedRequestAt(now.Add(-time.Hour), now.Add(-40*time.Minute))
	state := requestSnapshot(todo, done)
	state.HistoryBaseline = now.Add(-2 * time.Hour)
	fix, err := state.NewRetroFixBaseline("seat_done_median", "s1/bob", 1800, time.Hour, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if fix.Baseline != 1200 {
		t.Fatalf("wait baseline = %v, want seconds", fix.Baseline)
	}
	if got, err := state.VerifyRetroFix(fix, DefaultConfig(), now.Add(2*time.Hour)); err != nil || got.UnknownCode != "seat_missing" {
		t.Fatalf("empty wait window = %+v, %v", got, err)
	}
	fix.Seat = "missing/bob"
	if got, err := state.VerifyRetroFix(fix, DefaultConfig(), now.Add(2*time.Hour)); err != nil || got.UnknownCode != "seat_missing" {
		t.Fatalf("missing seat = %+v, %v", got, err)
	}
}

func TestRetroFixOwnerWaitMaxIsClipped(t *testing.T) {
	now := requestNow
	ask := requestMessage("q", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", now.Add(-90*time.Minute))
	done := requestMessage("done", "status", ask.Thread, reservedHuman, []string{"lead"}, "s1", now.Add(30*time.Minute), "q")
	done.Labels = []string{"done"}
	state := requestSnapshot(ask, done)
	view := state.retroRange(now.Add(-time.Hour), now, now, DefaultConfig())
	if view.OwnerWait == nil || view.OwnerWait.MaxSeconds != 3600 {
		t.Fatalf("clipped owner wait maximum = %+v", view.OwnerWait)
	}
}

func TestRetroFixUnknownBaselineAndMalformedContext(t *testing.T) {
	state := requestSnapshot()
	if _, err := state.NewRetroFixBaseline("closed", "", 1, time.Hour, DefaultConfig(), requestNow); err == nil || !strings.Contains(err.Error(), "history_baseline_unknown") {
		t.Fatalf("unknown baseline error = %v", err)
	}
	if _, err := state.NewRetroFixBaseline("open", "", 0, time.Hour, DefaultConfig(), requestNow); err == nil {
		t.Fatal("unsupported metric accepted")
	}
	if _, err := parseRetroFixContext(map[string]any{"event": RetroFixEvent}); err == nil {
		t.Fatal("missing measurement accepted")
	}
}
