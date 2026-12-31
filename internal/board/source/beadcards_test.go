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

// Seen in 0.329.0: a description that names its owner before the plain words
// in one paragraph lost its sentence, and the card read "Agent.". A label in
// bold was not read at all.
func TestBeadPlainLineCanFollowASentence(t *testing.T) {
	for _, label := range []string{"Owner: agent. In plain words:", "Owner: agent.\n\n**In plain words:**", "**In plain words**:"} {
		out, err := json.Marshal([]map[string]any{{"id": "demo-1", "title": "Close teams", "status": "open", "updated_at": "2026-12-31T00:00:00Z",
			"description": label + " the owner tells the coordinator to close a team.\n\nMore prose."}})
		if err != nil {
			t.Fatal(err)
		}
		res := source.Beads{}.Build(out, nil, time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC))
		if len(res.Items) != 1 || res.Items[0].BeadCards == nil || res.Items[0].BeadCards.PlainLine != "the owner tells the coordinator to close a team." {
			t.Errorf("%q: result = %+v, want the sentence after the label", label, res)
		}
	}
}

func TestBeadsRecordsLeaseExpiryForInProgressBeads(t *testing.T) {
	now := time.Date(2026, 12, 8, 21, 30, 0, 0, time.UTC)
	leaseExp := now.Add(-5 * time.Minute)
	rows := []map[string]any{
		{
			"id":               "demo-active",
			"title":            "Active leased bead",
			"status":           "in_progress",
			"assignee":         "builder",
			"updated_at":       now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
			"started_at":       now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
			"lease_expires_at": leaseExp.Format(time.RFC3339Nano),
		},
		{
			"id":               "demo-open",
			"title":            "Open bead ignores lease field",
			"status":           "open",
			"updated_at":       now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
			"lease_expires_at": leaseExp.Format(time.RFC3339Nano),
		},
	}
	out, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	res := source.Beads{}.Build(out, nil, now)
	if res.Status != board.StatusOK || len(res.Items) != 2 {
		t.Fatalf("result = %+v", res)
	}
	var activeLease, openLease time.Time
	for _, it := range res.Items {
		for _, ev := range it.Evidence {
			if ev.Field == board.FieldLeaseExpiresAt {
				if it.Ref.ID == "demo-active" {
					activeLease = ev.At
				} else {
					openLease = ev.At
				}
			}
		}
	}
	if !activeLease.Equal(leaseExp) {
		t.Fatalf("in_progress lease_expires_at = %v, want %v", activeLease, leaseExp)
	}
	if !openLease.IsZero() {
		t.Fatalf("open bead unexpectedly recorded lease_expires_at = %v", openLease)
	}
}
