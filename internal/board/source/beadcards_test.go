package source_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
)

// The bead minimum reads two native facts (the human label, the assignee),
// one door label pair and one plain-words line; a missing piece is a note on
// the card, never a floor problem. One row per rule of the convention.
func TestBeadCardsReadsTheMinimum(t *testing.T) {
	const description = "In plain words: Every card names its owner and its door.\nOwner: agent (claude)\nDoor: one-way: a release cannot be unpublished\n\nMore prose."
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		labels     []string
		assignee   string
		status     string
		wantState  board.State
		wantOwner  board.OwnerKind
		wantDoor   string
		wantMissed []string
	}{
		{name: "agent owner and one-way door", labels: []string{"door:one-way"}, assignee: "claude", status: "open",
			wantState: board.StateQueued, wantOwner: board.OwnerAgent, wantDoor: "one-way"},
		{name: "human label makes an open bead the owner's to do", labels: []string{"human", "door:one-way"}, assignee: "claude", status: "open",
			wantState: board.StateNeedsHuman, wantOwner: board.OwnerHuman, wantDoor: "one-way"},
		{name: "human label overrides the assignee in progress", labels: []string{"human"}, assignee: "claude", status: "in_progress",
			wantState: board.StateNeedsHuman, wantOwner: board.OwnerHuman, wantMissed: []string{"door not stated"}},
		{name: "human label on a closed bead keeps done", labels: []string{"human"}, status: "closed",
			wantState: board.StateDone, wantOwner: board.OwnerHuman, wantMissed: []string{"door not stated"}},
		{name: "no owner and no door named", status: "open",
			wantState: board.StateOpenUnowned, wantOwner: board.OwnerNone, wantMissed: []string{"an owner (no human label, no assignee)", "door not stated"}},
		{name: "conflicting door labels are no door", labels: []string{"door:one-way", "door:two-way"}, assignee: "claude", status: "open",
			wantState: board.StateQueued, wantOwner: board.OwnerAgent, wantMissed: []string{"one door label (it has both)", "door not stated"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := map[string]any{"id": "demo-1", "title": "Cards name owner and door", "status": tc.status,
				"description": description, "labels": tc.labels, "updated_at": now.Format(time.RFC3339Nano)}
			if tc.assignee != "" {
				row["assignee"] = tc.assignee
			}
			out, err := json.Marshal([]map[string]any{row})
			if err != nil {
				t.Fatal(err)
			}
			res := source.Beads{}.Build(out, nil, now)
			if res.Status != board.StatusOK || len(res.Items) != 1 {
				t.Fatalf("result = %+v", res)
			}
			it := res.Items[0]
			if it.State != tc.wantState {
				t.Errorf("state = %v, want %v", it.State, tc.wantState)
			}
			if it.Owner.Kind != tc.wantOwner {
				t.Errorf("owner kind = %v, want %v", it.Owner.Kind, tc.wantOwner)
			}
			if it.BeadCards == nil {
				t.Fatal("no bead cards facts")
			}
			if it.BeadCards.Door != tc.wantDoor {
				t.Errorf("door = %q, want %q", it.BeadCards.Door, tc.wantDoor)
			}
			if it.BeadCards.PlainLine != "Every card names its owner and its door." {
				t.Errorf("plain line = %q", it.BeadCards.PlainLine)
			}
			if len(it.BeadCards.Missing) != len(tc.wantMissed) {
				t.Fatalf("missing = %v, want %v", it.BeadCards.Missing, tc.wantMissed)
			}
			for i, missed := range tc.wantMissed {
				if it.BeadCards.Missing[i] != missed {
					t.Errorf("missing[%d] = %q, want %q", i, it.BeadCards.Missing[i], missed)
				}
			}
		})
	}
}
