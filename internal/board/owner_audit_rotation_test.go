package board

import (
	"fmt"
	"testing"
	"time"
)

func TestOwnerAuditGateRotatesReviewVerdict(t *testing.T) {
	f := newOwnerAuditFixture(t)
	f.state.Input.Results = []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK, Roster: []RosterEntry{{Session: "", Handle: "lead", Role: "lead"}}}}}
	f.reviewedVerdict(ownerAuditMessageID(1), "pass-task", "pass", "2026-01-01T00:00:00Z", 1)
	f.reviewedVerdict(ownerAuditMessageID(2), "fix-task", "fix", "2026-01-02T00:00:00Z", 1)
	cfg := DefaultConfig()
	cfg.OwnerAudit.Enabled = true
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	for i, want := range []string{"pass-task", "fix-task", "pass-task"} {
		decision, batch := f.state.OwnerAuditGate(cfg, now)
		if !decision.Due || batch.Task != want {
			t.Fatalf("round %d: gate = %+v, task = %q; want %q", i, decision, batch.Task, want)
		}
		questionID := fmt.Sprintf("batch-%d", i)
		question := Message{Namespace: f.root, Root: f.root, Key: f.root + "#" + questionID, ID: questionID,
			From: "lead", To: []string{"user"}, Kind: "question", Thread: "owner-audit", Created: now.Format(time.RFC3339),
			Labels: []string{OwnerAuditLabel}, Context: batch.Context()}
		answerID := questionID + "-answer"
		answer := Message{Namespace: f.root, Root: f.root, Key: f.root + "#" + answerID, ID: answerID,
			From: "user", To: []string{"lead"}, Kind: "decision", Thread: "owner-audit", Created: now.Add(time.Hour).Format(time.RFC3339),
			Labels: []string{OwnerAuditDeclinedLabel, "done"}, Refs: []string{questionID}}
		f.state.Messages[question.Key] = question
		f.state.Messages[answer.Key] = answer
		now = now.Add(OwnerAuditCooldown + time.Hour)
	}
}
