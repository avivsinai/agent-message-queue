package board

import (
	"testing"
	"time"
)

// A decision task folds only into a question that is itself an Inbox row:
// a question past the obligation rule (expired under 14d) folds nothing and
// the task keeps its row with "The options have not been sent yet." Seen in
// review round two of agent-message-queue-x36b.10: a 30-day-old question
// made the task vanish from the Inbox and the counts.
func TestZZExpiredQuestionFoldsNothing(t *testing.T) {
	now := requestNow
	opt := `{"decision":{"options":[{"label":"Go"},{"label":"No"}]},"task_ref":"demo-9"}`
	s, _ := atkSnap(now, false, StateNeedsHuman, "decision", Owner{}, opt)
	for k, m := range s.Messages {
		m.Created = now.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)
		s.Messages[k] = m
	}
	m := s.Project(DefaultConfig(), now, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("items=%d, want 1: the task must keep its row", len(m.Inbox.Items))
	}
	it := m.Inbox.Items[0]
	if it.Kind != "bead" || it.Summary != "The options have not been sent yet." {
		t.Fatalf("row kind=%q summary=%q, want the unsent-options task row", it.Kind, it.Summary)
	}
}
