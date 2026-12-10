package board

import (
	"strings"
	"testing"
	"time"
)

func retroFixFixture(t *testing.T) (Snapshot, RetroFixBaseline, Message) {
	t.Helper()
	assigned := requestNow.Add(-2 * time.Hour)
	state := requestSnapshot()
	state.HistoryBaseline = assigned.Add(-time.Hour)
	fix, err := state.NewRetroFixBaseline("closed", "", 1, time.Hour, DefaultConfig(), assigned)
	if err != nil {
		t.Fatal(err)
	}
	todo := requestMessage("fix-todo", "todo", "p2p/user__worker", reservedHuman, []string{"worker"}, "", assigned)
	todo.Labels = []string{RetroFixEvent}
	todo.Context = NewRetroFixContext(fix)
	return state, fix, todo
}

func retroFixtureClose(todo Message, fix RetroFixBaseline) Message {
	closer := requestMessage("fix-close", "status", todo.Thread, "worker", []string{reservedHuman}, "", fix.Started.Add(150*time.Minute), todo.ID)
	closer.Labels = []string{"done"}
	// A closer's claim must never become the measurement.
	closer.Context = map[string]any{"value": 5, "verified": true}
	return closer
}

func TestRetroFixReportsUseBoardMeasurementAndCloseWindow(t *testing.T) {
	state, fix, todo := retroFixFixture(t)
	state.Messages[todo.Key] = todo
	opened, closed := closedRequestAt(fix.Started, fix.Started.Add(30*time.Minute))
	state.Messages[opened.Key], state.Messages[closed.Key] = opened, closed
	closer := retroFixtureClose(todo, fix)
	state.Messages[closer.Key] = closer
	now := fix.Started.Add(3 * time.Hour)
	report := state.RetroFixReports(fix.Started, now, DefaultConfig(), now)
	if len(report) != 1 || report[0].Status != "verified" || report[0].Value == nil || *report[0].Value != 1 {
		t.Fatalf("board measurement was replaced by closer context: %+v", report)
	}
	var out strings.Builder
	if err := WriteRetroFixReports(&out, report); err != nil || !strings.Contains(out.String(), "verified") {
		t.Fatalf("report text = %s, %v", out.String(), err)
	}
	if next := state.RetroFixReports(now, now.Add(time.Hour), DefaultConfig(), now.Add(time.Hour)); len(next) != 0 {
		t.Fatalf("closed fix leaked into next window = %+v", next)
	}
	if again := state.RetroFixReports(fix.Started, now, DefaultConfig(), now); len(again) != 1 || again[0].Status != "verified" {
		t.Fatalf("repeat read differs = %+v", again)
	}

	closer.From = reservedHuman
	state.Messages[closer.Key] = closer
	other := state.RetroFixReports(fix.Started, now, DefaultConfig(), now)
	if len(other) != 1 || !other[0].Open || other[0].Status != "verified" {
		t.Fatalf("another sender changed the open task = %+v", other)
	}
}

func TestRetroFixCloseStatusRejectsAnotherOwner(t *testing.T) {
	_, _, todo := retroFixFixture(t)
	opener := obligationEntry(todo, "")
	entry := opener
	entry.From = "someone-else"
	status, code := retroFixCloseStatus(&opener, &entry)
	if status != "unknown" || code != "closed_by_other" {
		t.Fatalf("other close = %s/%s", status, code)
	}
}

func TestRetroFixReportsRejectBadCoverage(t *testing.T) {
	state, fix, todo := retroFixFixture(t)
	state.Messages[todo.Key] = todo
	opened, closed := closedRequestAt(fix.Started, fix.Started.Add(30*time.Minute))
	state.Messages[opened.Key], state.Messages[closed.Key] = opened, closed
	closer := retroFixtureClose(todo, fix)
	state.Messages[closer.Key] = closer
	now := fix.Started.Add(3 * time.Hour)
	state.PrunedBefore = fix.Started.Add(time.Minute)
	report := state.RetroFixReports(fix.Started, now, DefaultConfig(), now)
	if len(report) != 1 || report[0].Status != "unknown" || report[0].Code != "history_pruned" || report[0].Value != nil {
		t.Fatalf("pruned history fabricated measurement = %+v", report)
	}
	state.PrunedBefore = time.Time{}
	state.Input.Results = state.Input.Results[:1]
	report = state.RetroFixReports(fix.Started, now, DefaultConfig(), now)
	if len(report) != 1 || report[0].Code != "history_unavailable" || report[0].Value != nil {
		t.Fatalf("missing history fabricated measurement = %+v", report)
	}
}

func TestRetroFixReportsKeepOpenTaskUnknownBeforeFullWindow(t *testing.T) {
	state, fix, todo := retroFixFixture(t)
	state.Messages[todo.Key] = todo
	report := state.RetroFixReports(fix.Started, fix.Started.Add(3*time.Hour), DefaultConfig(), fix.Started.Add(30*time.Minute))
	if len(report) != 1 || report[0].Status != "unknown" || report[0].Code != "incomplete_window" || report[0].Value != nil || !report[0].Open {
		t.Fatalf("open partial fix = %+v", report)
	}
}

func TestRetroFixDoesNotCountItsOwnClosure(t *testing.T) {
	state, fix, todo := retroFixFixture(t)
	state.Messages[todo.Key] = todo
	closer := retroFixtureClose(todo, fix)
	state.Messages[closer.Key] = closer
	got, err := state.VerifyRetroFix(fix, DefaultConfig(), fix.Started.Add(3*time.Hour))
	if err != nil || got.UnknownCode != "" || got.Value != 0 || got.Verified {
		t.Fatalf("own fix todo changed its metric = %+v, %v", got, err)
	}
}

func TestRetroFixClosedEmptySeatIsZeroInCompleteHistory(t *testing.T) {
	state, fix, _ := retroFixFixture(t)
	fix.Seat = "empty/worker"
	got, err := state.VerifyRetroFix(fix, DefaultConfig(), fix.Started.Add(time.Hour))
	if err != nil || got.UnknownCode != "" || got.Value != 0 || got.Verified {
		t.Fatalf("empty complete seat = %+v, %v", got, err)
	}
}
