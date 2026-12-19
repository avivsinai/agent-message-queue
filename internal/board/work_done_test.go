package board

import (
	"testing"
	"time"
)

func TestBuildWorkDone(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "finished states", run: buildWorkDoneFinishedStates},
		{name: "ordering and missing data", run: buildWorkDoneOrderingAndMissingData},
	} {
		t.Run(test.name, test.run)
	}
}

// A source's last update appeared as the finish time.
func buildWorkDoneFinishedStates(t *testing.T) {
	at := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	finished := at.Add(-time.Minute)
	tests := []struct {
		name           string
		card           Card
		wantState      string
		wantFinished   string
		wantFinishedAt time.Time
	}{
		{name: "shipped", card: Card{ID: "bead:demo-shipped", Title: "Retry helper", HistoryStatus: "completed", UpdatedAt: at,
			Owners: []Owner{{Handle: "builder", Display: "Builder", Session: "alpha"}},
			Items: []Item{
				{Ref: Ref{Kind: RefBead, ID: "demo-shipped"}, State: StateDone, Reason: Reason{Since: finished}},
				{Ref: Ref{Kind: RefForge, ID: "github.com/demo/project#12"}, State: StateDone, Reason: Reason{Since: finished}, Evidence: []Evidence{{Field: "type", Value: ForgePullRequest, URL: "https://github.com/demo/project/pull/12"}}},
			}}, wantState: "completed", wantFinished: "Shipped", wantFinishedAt: finished},
		{name: "cancelled", card: Card{ID: "bead:demo-cancelled", Title: "Old fallback", Cancelled: true, HistoryStatus: "owner-cancelled", UpdatedAt: at,
			Owners: []Owner{{Handle: "lead", Session: "beta"}}}, wantState: "owner-cancelled", wantFinished: "Cancelled"},
		{name: "no longer tracked", card: Card{ID: "bead:demo-untracked", Title: "Pager", HistoryStatus: "not reported", UpdatedAt: at},
			wantState: "not reported", wantFinished: "No longer tracked"},
		// Hidden historical cards lost their recorded state label.
		{name: "recorded state", card: Card{ID: "bead:demo-recorded", HistoryStatus: "recorded active", UpdatedAt: at},
			wantState: "recorded active", wantFinished: "recorded active"},
		// Completed work without a close time appeared Shipped.
		{name: "completion time unknown", card: Card{ID: "bead:demo-no-close-time", HistoryStatus: "completed", UpdatedAt: at,
			Items: []Item{{Ref: Ref{Kind: RefBead, ID: "demo-no-close-time"}, State: StateDone}}},
			wantState: "completed", wantFinished: "Done"},
		// A merge into a stack branch appeared as default-branch delivery.
		{name: "stack merge", card: Card{ID: "github.com/demo/project#14", HistoryStatus: "completed", UpdatedAt: at,
			Items: []Item{{Ref: Ref{Kind: RefForge, ID: "github.com/demo/project#14"}, State: StateDone, Reason: Reason{Since: finished},
				Evidence: []Evidence{{Field: "default_base_merge", Value: "false"}}}}},
			wantState: "completed", wantFinished: "Done"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rows := BuildWorkDone(Model{Historical: []Card{test.card}})
			if len(rows) != 1 {
				t.Fatalf("rows = %d, want 1", len(rows))
			}
			row := rows[0]
			if row.ID != test.card.ID || row.Title != test.card.Title || row.State != test.wantState || row.Finished != test.wantFinished {
				t.Errorf("row = %+v", row)
			}
			if !row.FinishedAt.Equal(test.wantFinishedAt) || !row.UpdatedAt.Equal(at) {
				t.Errorf("times = finished %v, updated %v; want finished %v, updated %v", row.FinishedAt, row.UpdatedAt, test.wantFinishedAt, at)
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

// Rows ignored finish time and last update when ordering.
func buildWorkDoneOrderingAndMissingData(t *testing.T) {
	at := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		cards     []Card
		wantIDs   []string
		wantZero  bool
		wantLinks []string
	}{
		{name: "newest update first and id ascending breaks a tie",
			cards:   []Card{{ID: "b", UpdatedAt: at.Add(-time.Hour)}, {ID: "z", UpdatedAt: at}, {ID: "a", UpdatedAt: at}},
			wantIDs: []string{"a", "z", "b"}},
		{name: "finish time takes precedence over last update",
			cards: []Card{workDoneTestCard("fallback", at, time.Time{}), workDoneTestCard("finished", at.Add(-24*time.Hour), at.Add(time.Hour)),
				workDoneTestCard("older", at.Add(-time.Hour), time.Time{})},
			wantIDs: []string{"finished", "fallback", "older"}},
		{name: "missing finish and update times sort last and stay zero",
			cards: []Card{{ID: "unknown"}, {ID: "known", UpdatedAt: at}}, wantIDs: []string{"known", "unknown"}, wantZero: true},
		{name: "missing link stays empty",
			cards: []Card{{ID: "plain", UpdatedAt: at}}, wantIDs: []string{"plain"}, wantLinks: []string{""}},
		{name: "only an existing public URL becomes a link",
			cards: []Card{{ID: "linked", UpdatedAt: at, Items: []Item{{Evidence: []Evidence{
				{URL: "javascript:alert(1)"}, {URL: "https://github.com/demo/project/pull/13"}}}}}},
			wantIDs: []string{"linked"}, wantLinks: []string{"https://github.com/demo/project/pull/13"}},
		// A secondary alias's CI link hid the card item's link.
		{name: "card item link comes before secondary aliases",
			cards: []Card{{ID: "bead:demo-linked", UpdatedAt: at, Items: []Item{
				{Ref: Ref{Kind: RefForge, ID: "github.com/demo/project#99"}, Evidence: []Evidence{{URL: "https://github.com/demo/project/actions/runs/99"}}},
				{Ref: Ref{Kind: RefBead, ID: "demo-linked"}, Evidence: []Evidence{{URL: "https://github.com/demo/project/pull/14"}}},
			}}}, wantIDs: []string{"bead:demo-linked"}, wantLinks: []string{"https://github.com/demo/project/pull/14"}},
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
				if test.wantZero && id == "unknown" && (!rows[i].FinishedAt.IsZero() || !rows[i].UpdatedAt.IsZero()) {
					t.Errorf("unknown times = finished %v, updated %v", rows[i].FinishedAt, rows[i].UpdatedAt)
				}
				if test.wantZero && id == "known" && (!rows[i].FinishedAt.IsZero() || !rows[i].UpdatedAt.Equal(at)) {
					t.Errorf("known times = finished %v, updated %v", rows[i].FinishedAt, rows[i].UpdatedAt)
				}
				if test.wantLinks != nil && rows[i].Link != test.wantLinks[i] {
					t.Errorf("row %d Link = %q, want %q", i, rows[i].Link, test.wantLinks[i])
				}
			}
		})
	}
}

func workDoneTestCard(id string, updated, finished time.Time) Card {
	card := Card{ID: id, UpdatedAt: updated}
	if !finished.IsZero() {
		card.HistoryStatus = "completed"
		card.Items = []Item{{Ref: Ref{Kind: RefBead, ID: id}, State: StateDone, Reason: Reason{Since: finished}}}
	}
	return card
}
