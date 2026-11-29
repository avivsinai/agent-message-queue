package board

import (
	"testing"
	"time"
)

// Bead agent-message-queue-8m79. On main the pane's waiting list is built
// only from the Needs-you column's task cards, so owner questions and
// review requests never reach waiting_total - waiting_omitted rows; the
// pane prints "everything waits on a card" and omits three of four items.
func TestPaneWaitingIsTheInboxUpToTheCap(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	q := OwnerItem{ID: "r#q1", Kind: "question", Title: "Pick a colour", Summary: "Red or blue?", Since: now.Add(-time.Hour), Blocking: true}
	rr := OwnerItem{ID: "r#rr1", Kind: "review_request", Title: "Review the cursor-patch", Since: now.Add(-2 * time.Hour)}
	read := Action{Purpose: ActionContext, Command: "amq thread read r#q1"}
	q.Read = &read
	m := Model{
		Columns: []ColumnView{
			{ID: ColumnWaiting, Cards: []Card{{ID: "bead-1", Title: "A task card", Stage: StageBlocked, Reason: Reason{Text: "waiting for tests", Since: now.Add(-15 * time.Minute)}, Actions: []Action{{Purpose: ActionContext, Command: "bd show bead-1"}}}}},
			{ID: ColumnInFlight, Cards: []Card{{ID: "bead-2", Title: "Inflight bead"}}},
		},
		Inbox: Inbox{Items: []OwnerItem{q, {ID: "bead-1", Kind: "bead", Title: "A task card", Since: now.Add(-30 * time.Minute)}, rr}},
	}
	p := ProjectPane(m)
	if p.WaitingTotal != 3 {
		t.Fatalf("waiting_total = %d, want 3 (the Inbox)", p.WaitingTotal)
	}
	if len(p.Waiting) != 3 {
		t.Fatalf("len(Waiting) = %d, want 3 (every inbox item listed once). Got %+v", len(p.Waiting), p.Waiting)
	}
	if p.WaitingOmitted != 0 {
		t.Fatalf("waiting_omitted = %d, want 0 (nothing omitted under the cap)", p.WaitingOmitted)
	}
	first := p.Waiting[0]
	if first.Kind != "question" || !first.Blocking {
		t.Fatalf("first row kind = %q blocking = %v, want a blocking question", first.Kind, first.Blocking)
	}
	if first.Command != read.Command {
		t.Fatalf("first row command = %q, want the Inbox's read command %q", first.Command, read.Command)
	}
	if first.ID != inboxAnchor(q.ID) || first.TaskID != "" {
		t.Fatalf("question row ID = %q task_id = %q, want the page's Inbox anchor and no message key in task_id", first.ID, first.TaskID)
	}
	card := p.Waiting[1]
	if card.TaskID != "bead-1" || card.Stage != StageBlocked || card.Reason != "waiting for tests" || card.Command != "bd show bead-1" {
		t.Fatalf("waiting[1] = %+v, want all task card presentation fields preserved", card)
	}
	if p.Waiting[2].Kind != "review_request" {
		t.Fatalf("third row kind = %q, want review_request", p.Waiting[2].Kind)
	}
}

// When the Inbox holds more than paneWaitingLimit items, beyond the cap
// rows drop and waiting_omitted reports the dropped count, never negative.
func TestPaneWaitingCapReportsOmitted(t *testing.T) {
	items := make([]OwnerItem, paneWaitingLimit+3)
	now := time.Now()
	for i := range items {
		items[i] = OwnerItem{ID: "r#" + string(rune('a'+i%26)), Kind: "question", Title: "q", Since: now}
	}
	p := ProjectPane(Model{Inbox: Inbox{Items: items}})
	if len(p.Waiting) != paneWaitingLimit {
		t.Fatalf("len(Waiting) = %d, want capped at %d", len(p.Waiting), paneWaitingLimit)
	}
	if p.WaitingOmitted != 3 {
		t.Fatalf("waiting_omitted = %d, want 3", p.WaitingOmitted)
	}
}
