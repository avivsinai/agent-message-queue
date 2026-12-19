package board

import (
	"testing"
	"time"
)

func TestBuildWorkDoneFinishedStates(t *testing.T) {
	at := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	tests := []struct {
		name         string
		card         Card
		wantState    string
		wantFinished string
	}{
		{name: "shipped", card: Card{ID: "bead:demo-shipped", Title: "Retry helper", HistoryStatus: "completed", UpdatedAt: at,
			Owners: []Owner{{Handle: "builder", Display: "Builder", Session: "alpha"}},
			Items:  []Item{{State: StateDone, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest, URL: "https://github.com/demo/project/pull/12"}}}}},
			wantState: "completed", wantFinished: "Shipped"},
		{name: "cancelled", card: Card{ID: "bead:demo-cancelled", Title: "Old fallback", Cancelled: true, HistoryStatus: "owner-cancelled", UpdatedAt: at,
			Owners: []Owner{{Handle: "lead", Session: "beta"}}}, wantState: "owner-cancelled", wantFinished: "Cancelled"},
		{name: "no longer tracked", card: Card{ID: "bead:demo-untracked", Title: "Pager", HistoryStatus: "not reported", UpdatedAt: at},
			wantState: "not reported", wantFinished: "No longer tracked"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rows := BuildWorkDone(Model{Historical: []Card{test.card}})
			if len(rows) != 1 {
				t.Fatalf("rows = %d, want 1", len(rows))
			}
			row := rows[0]
			if row.ID != test.card.ID || row.Title != test.card.Title || row.State != test.wantState || row.Finished != test.wantFinished || !row.FinishedAt.Equal(at) {
				t.Errorf("row = %+v", row)
			}
			if test.name == "shipped" && (row.Session != "alpha" || row.Owner != "Builder" || row.Link != "https://github.com/demo/project/pull/12") {
				t.Errorf("shipped owner or link = %+v", row)
			}
			if test.name == "cancelled" && (row.Session != "beta" || row.Owner != "lead") {
				t.Errorf("cancelled owner = %+v", row)
			}
		})
	}
}

func TestBuildWorkDoneOrderingAndMissingData(t *testing.T) {
	at := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		cards     []Card
		wantIDs   []string
		wantZero  bool
		wantLinks []string
	}{
		{name: "newest first and id ascending breaks a tie",
			cards:   []Card{{ID: "b", UpdatedAt: at.Add(-time.Hour)}, {ID: "z", UpdatedAt: at}, {ID: "a", UpdatedAt: at}},
			wantIDs: []string{"a", "z", "b"}},
		{name: "missing finish time sorts last and stays zero",
			cards: []Card{{ID: "unknown"}, {ID: "known", UpdatedAt: at}}, wantIDs: []string{"known", "unknown"}, wantZero: true},
		{name: "missing link stays empty",
			cards: []Card{{ID: "plain", UpdatedAt: at}}, wantIDs: []string{"plain"}, wantLinks: []string{""}},
		{name: "only an existing public URL becomes a link",
			cards: []Card{{ID: "linked", UpdatedAt: at, Items: []Item{{Evidence: []Evidence{
				{URL: "javascript:alert(1)"}, {URL: "https://github.com/demo/project/pull/13"}}}}}},
			wantIDs: []string{"linked"}, wantLinks: []string{"https://github.com/demo/project/pull/13"}},
		{name: "empty input", wantIDs: []string{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rows := BuildWorkDone(Model{Historical: test.cards})
			if len(rows) != len(test.wantIDs) {
				t.Fatalf("rows = %d, want %d", len(rows), len(test.wantIDs))
			}
			for i, id := range test.wantIDs {
				if rows[i].ID != id {
					t.Errorf("row %d ID = %q, want %q", i, rows[i].ID, id)
				}
				if test.wantZero && rows[i].FinishedAt.IsZero() != (id == "unknown") {
					t.Errorf("row %d FinishedAt = %v", i, rows[i].FinishedAt)
				}
				if test.wantLinks != nil && rows[i].Link != test.wantLinks[i] {
					t.Errorf("row %d Link = %q, want %q", i, rows[i].Link, test.wantLinks[i])
				}
			}
		})
	}
}
