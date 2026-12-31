package board

import (
	"testing"
	"time"
)

// Review finding: enabled partial sources were incorrectly listed as lead problems.
func TestBuildHealthProblems(t *testing.T) {
	failed := func(names ...string) []SourceView {
		sources := make([]SourceView, 0, len(names))
		for _, name := range names {
			sources = append(sources, SourceView{Name: name, Status: StatusDegraded, ReadFailed: true, Detail: "read failed"})
		}
		return sources
	}
	now := healthProblemsFixture(nil, nil).GeneratedAt
	prompt := func(session string) Station {
		return Station{Session: session, Handle: "held", State: StationDialog, Dialog: &SeatDialog{State: "open", What: "tool", OpenedAt: now.Add(-time.Hour)}}
	}
	deadWake := func(session string) Station {
		return Station{Session: session, Handle: "dark", Counted: true, Doorbell: &SeatDoorbell{State: "no_wake"}}
	}
	for _, row := range []struct {
		name        string
		sources     []SourceView
		stations    []Station
		wantVisible int
		wantHidden  int
		wantPrompts int
	}{
		{name: "none"},
		{name: "exactly five", sources: failed("a", "b", "c", "d", "e"), wantVisible: 5},
		{name: "six keeps one hidden", sources: failed("f", "e", "d", "c", "b", "a"), wantVisible: 5, wantHidden: 1},
		{name: "partly read enabled source stays in Sources", sources: []SourceView{{Name: "usage", Status: StatusOK, Partial: true, Coverage: Coverage{Detail: "one file unread"}}}},
		{name: "disabled partial source", sources: []SourceView{{Name: "usage", Status: StatusDisabled, Partial: true}}},
		// Review finding: a failed source and four dead wakes pushed a
		// prompt into the closed fold, while the lead fact said that it
		// waits for the owner. A prompt for the owner stands first and
		// never folds; the limit counts the other rows.
		{name: "prompt behind five graver rows", sources: failed("a"), stations: []Station{deadWake("s1"), deadWake("s2"), deadWake("s3"), deadWake("s4"), prompt("zeta")}, wantVisible: 6, wantPrompts: 1},
		{name: "six prompts", stations: []Station{prompt("s1"), prompt("s2"), prompt("s3"), prompt("s4"), prompt("s5"), prompt("s6")}, wantVisible: 6, wantPrompts: 6},
	} {
		t.Run(row.name, func(t *testing.T) {
			model := healthProblemsFixture(row.sources, row.stations)
			visible, hidden := buildHealthProblems(statusForModel(model))
			if len(visible) != row.wantVisible || len(hidden) != row.wantHidden {
				t.Fatalf("visible/hidden = %d/%d, want %d/%d: %#v %#v", len(visible), len(hidden), row.wantVisible, row.wantHidden, visible, hidden)
			}
			for i := range row.wantPrompts {
				if visible[i].State != string(ProblemSeatWaitsOnDialog) {
					t.Fatalf("row %d is %s %s, want the %d prompts for the owner first: %#v", i, visible[i].State, visible[i].Name, row.wantPrompts, visible)
				}
			}
			if names := healthProblemNames(append(append([]HealthProblem{}, visible[row.wantPrompts:]...), hidden...)); !healthProblemNamesSorted(names) {
				t.Fatalf("tied source problems are not stable: %v", names)
			}
		})
	}
}

// Review finding: different problem kinds with equal severity kept builder order.
func TestBuildHealthProblemsOrdersEqualSeverityByName(t *testing.T) {
	model := healthProblemsFixture(nil, []Station{
		{Session: "zeta", Handle: "worker", State: StationModelError, StateWhy: "model stopped"},
		{Session: "alpha", Handle: "worker", State: StationLimit, Now: []string{"card-1"}},
	})
	visible, hidden := buildHealthProblems(statusForModel(model))
	if len(visible) != 2 || len(hidden) != 0 {
		t.Fatalf("equal-severity rows = %#v %#v", visible, hidden)
	}
	if visible[0].Name != "alpha/worker" || visible[0].State != string(ProblemSeatAtLimit) ||
		visible[1].Name != "zeta/worker" || visible[1].State != string(ProblemSeatModelError) {
		t.Fatalf("equal-severity order = %#v", visible)
	}
}

func healthProblemsFixture(sources []SourceView, stations []Station) Model {
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	return Model{PublishedAt: now.Add(-time.Minute), GeneratedAt: now, Config: DefaultConfig(), Sources: sources, Stations: stations}
}

func healthProblemNames(rows []HealthProblem) []string {
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return names
}

func healthProblemNamesSorted(names []string) bool {
	for index := 1; index < len(names); index++ {
		if names[index-1] > names[index] {
			return false
		}
	}
	return true
}
