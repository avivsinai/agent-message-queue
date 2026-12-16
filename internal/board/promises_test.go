package board

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func promiseInstructionForTest(due string) OwnerInstruction {
	return OwnerInstruction{ID: "instruction-1", Type: "instruction", State: "open", PromotionID: "promote-1",
		PromotedAt: "2026-12-15T12:00:00Z", Assignee: "lead", Promises: []instruction.Promise{{
			Number: 2, Text: "private promise wording", State: instruction.PromiseStateOpen, Due: due,
		}}}
}

func TestDeviatedInstructionDoesNotShowPromiseOverdue(t *testing.T) {
	row := promiseInstructionForTest("2026-12-16T18:00:00Z")
	row.State = instruction.StateDeviated
	model := Model{InstructionsRead: true, Instructions: []OwnerInstruction{row}, GeneratedAt: time.Date(2026, 12, 16, 19, 0, 0, 0, time.UTC)}
	page := buildInstructionPage(model)
	if len(page.Rows) != 1 || len(page.Rows[0].PromiseRows) != 1 || page.Rows[0].PromiseRows[0].Overdue {
		t.Fatalf("deviated promise page = %#v", page.Rows)
	}
	var text strings.Builder
	if err := WriteViewText(&text, model, "instructions"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text.String(), "PROMISE OVERDUE") || !strings.Contains(text.String(), "PROMISE #2") {
		t.Fatalf("deviated promise text = %q", text.String())
	}
}

func TestPromiseFloorRedactsTextAndCloseClears(t *testing.T) {
	// The due time itself is overdue.
	now := time.Date(2026, 12, 16, 18, 0, 0, 0, time.UTC)
	row := promiseInstructionForTest("2026-12-16T18:00:00Z")
	model := Model{Schema: Schema, Generation: 1, PublishedAt: now, GeneratedAt: now, InstructionsRead: true, Instructions: []OwnerInstruction{row}}
	problems, err := Check(model, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	var found []Problem
	for _, problem := range problems {
		if problem.Kind == ProblemPromiseOverdue {
			found = append(found, problem)
		}
	}
	if len(found) != 1 || found[0].Text != "PROMISE OVERDUE instruction-1#2 due 2026-12-16T18:00:00Z" ||
		found[0].Request != "instruction-1#2" || found[0].CardID != "2026-12-16T18:00:00Z" {
		t.Fatalf("promise problems = %#v", found)
	}
	// Public floor JSON keeps identity and due but never the owner-only promise text.
	public, err := json.Marshal(found[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(public), "private promise wording") || !strings.Contains(string(public), "instruction-1#2") || !strings.Contains(string(public), "2026-12-16T18:00:00Z") {
		t.Fatalf("public promise problem = %s", public)
	}
	var ownerText strings.Builder
	writeInstructions(&ownerText, model)
	if !strings.Contains(ownerText.String(), "PROMISE OVERDUE #2") || !strings.Contains(ownerText.String(), "private promise wording") {
		t.Fatalf("owner instruction output = %q", ownerText.String())
	}
	row.Promises[0].State = instruction.PromiseStateDone
	model.Instructions[0] = row
	problems, err = Check(model, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		if problem.Kind == ProblemPromiseOverdue {
			t.Fatalf("closed promise remains on floor: %#v", problem)
		}
	}
}

func TestPromiseNoticeOncePerDueRevision(t *testing.T) {
	plan, runner := noticeTestPlan(t, noticeStore(t))
	plan.Recipients = []string{"lead"}
	now := time.Now().UTC()
	due := now.Add(-time.Hour)
	row := promiseInstructionForTest(due.Format(time.RFC3339))
	// A fixed promotion time would raise instruction_overdue after 24 hours.
	row.PromotedAt = now.Format(time.RFC3339)
	plan.Projected = func(_ Snapshot, projectedAt time.Time) Model {
		row.Promises[0].Due = due.Format(time.RFC3339)
		return Model{Schema: Schema, Generation: 1, PublishedAt: projectedAt, GeneratedAt: projectedAt,
			InstructionsRead: true, Instructions: []OwnerInstruction{row}}
	}
	notify := func() NotifyReport {
		return Notify(context.Background(), plan)
	}
	if report := notify(); report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
		t.Fatalf("first notice = %+v, calls=%d", report, len(runner.calls))
	}
	if strings.Contains(runner.calls[0].body, "private promise wording") || !strings.Contains(runner.calls[0].body, "PROMISE OVERDUE") {
		t.Fatalf("notice body = %q", runner.calls[0].body)
	}
	if report := notify(); report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
		t.Fatalf("same due sent again = %+v, calls=%d", report, len(runner.calls))
	}
	due = now.Add(time.Hour)
	if report := notify(); report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 || len(report.Problems) != 0 {
		t.Fatalf("future re-date did not stop old problem = %+v, calls=%d", report, len(runner.calls))
	}
	due = now.Add(30 * time.Minute)
	if report := notify(); report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
		t.Fatalf("future promise produced a notice = %+v, calls=%d", report, len(runner.calls))
	}
	due = now.Add(-30 * time.Minute)
	if report := notify(); report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 {
		t.Fatalf("new due did not produce exactly one notice = %+v, calls=%d", report, len(runner.calls))
	}
	// A re-date from one past due to another past due is a new incident.
	due = now.Add(-10 * time.Minute)
	if report := notify(); report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 3 {
		t.Fatalf("direct overdue re-date did not produce one notice = %+v, calls=%d", report, len(runner.calls))
	}
	row.Promises[0].State = instruction.PromiseStateDone
	if report := notify(); report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 3 || len(report.Problems) != 0 {
		t.Fatalf("close did not clear promise = %+v, calls=%d", report, len(runner.calls))
	}
}
