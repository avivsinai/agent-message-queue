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

func retroFixtureClose(todo Message, fix RetroFixBaseline, value float64, verified bool) Message {
	closer := requestMessage("fix-close", "status", todo.Thread, "worker", []string{reservedHuman}, "", fix.Started.Add(150*time.Minute), todo.ID)
	closer.Labels = []string{"done"}
	closer.Context = map[string]any{
		"event": RetroFixResultEvent, "todo_id": todo.ID, "value": value, "verified": verified,
		"since": fix.Started.Add(fix.Period).Format(time.RFC3339Nano),
		"until": fix.Started.Add(2 * fix.Period).Format(time.RFC3339Nano),
	}
	return closer
}

func TestRetroFixReportsRespectCloseEvidenceAndWindow(t *testing.T) {
	state, fix, todo := retroFixFixture(t)
	state.Messages[todo.Key] = todo
	opened, closed := closedRequestAt(fix.Started.Add(time.Hour), fix.Started.Add(90*time.Minute))
	state.Messages[opened.Key], state.Messages[closed.Key] = opened, closed
	closer := retroFixtureClose(todo, fix, 1, true)
	state.Messages[closer.Key] = closer
	now := fix.Started.Add(3 * time.Hour)

	report := state.RetroFixReports(fix.Started, now, DefaultConfig(), now)
	if len(report) != 1 || report[0].Status != "verified" || report[0].Value == nil || *report[0].Value != 1 {
		t.Fatalf("closed verified report = %+v", report)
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

	closer.Context = nil
	state.Messages[closer.Key] = closer
	plain := state.RetroFixReports(fix.Started, now, DefaultConfig(), now)
	if len(plain) != 1 || plain[0].Status != "unknown" || plain[0].Code != "missing_result" {
		t.Fatalf("untyped close became verified = %+v", plain)
	}
	closer.Context = map[string]any{"event": RetroFixResultEvent, "todo_id": todo.ID,
		"value": float64(0), "verified": true,
		"since": fix.Started.Add(fix.Period).Format(time.RFC3339Nano),
		"until": fix.Started.Add(2 * fix.Period).Format(time.RFC3339Nano)}
	state.Messages[closer.Key] = closer
	bad := state.RetroFixReports(fix.Started, now, DefaultConfig(), now)
	if len(bad) != 1 || bad[0].Status != "unknown" || bad[0].Code != "invalid_result" {
		t.Fatalf("false verification claim accepted = %+v", bad)
	}
}

func TestRetroFixReportsKeepOpenTaskVisible(t *testing.T) {
	state, fix, todo := retroFixFixture(t)
	state.Messages[todo.Key] = todo
	report := state.RetroFixReports(fix.Started, fix.Started.Add(3*time.Hour), DefaultConfig(), fix.Started.Add(time.Hour))
	if len(report) != 1 || report[0].Status != "not yet" || report[0].Value != nil || !report[0].Open {
		t.Fatalf("open partial fix = %+v", report)
	}
}
