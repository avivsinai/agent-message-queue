package board

import (
	"strings"
	"testing"
	"time"
)

func TestBuildHealthProblems(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "lead problems", run: healthProblemLeadCases},
		{name: "equal severity name order", run: buildHealthProblemsOrdersEqualSeverityByName},
		{name: "station fields", run: buildHealthProblemsUsesStationFields},
	} {
		t.Run(test.name, test.run)
	}
}

// Enabled partial sources appeared as lead problems.
func healthProblemLeadCases(t *testing.T) {
	failed := func(names ...string) []SourceView {
		sources := make([]SourceView, 0, len(names))
		for _, name := range names {
			sources = append(sources, SourceView{Name: name, Status: StatusDegraded, ReadFailed: true, Detail: "read failed"})
		}
		return sources
	}
	for _, row := range []struct {
		name        string
		sources     []SourceView
		wantVisible int
		wantHidden  int
	}{
		{name: "none"},
		{name: "exactly five", sources: failed("a", "b", "c", "d", "e"), wantVisible: 5},
		{name: "six keeps one hidden", sources: failed("f", "e", "d", "c", "b", "a"), wantVisible: 5, wantHidden: 1},
		{name: "partly read enabled source stays in Sources", sources: []SourceView{{Name: "usage", Status: StatusOK, Partial: true, Coverage: Coverage{Detail: "one file unread"}}}},
		{name: "disabled partial source", sources: []SourceView{{Name: "usage", Status: StatusDisabled, Partial: true}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			model := healthProblemsFixture(row.sources, nil)
			visible, hidden := BuildHealthProblems(model)
			if len(visible) != row.wantVisible || len(hidden) != row.wantHidden {
				t.Fatalf("visible/hidden = %d/%d, want %d/%d: %#v %#v", len(visible), len(hidden), row.wantVisible, row.wantHidden, visible, hidden)
			}
			if names := healthProblemNames(append(append([]HealthProblem{}, visible...), hidden...)); !healthProblemNamesSorted(names) {
				t.Fatalf("tied source problems are not stable: %v", names)
			}
		})
	}
}

func buildHealthProblemsUsesStationFields(t *testing.T) {
	model := healthProblemsFixture(nil, []Station{{Session: "team", Handle: "coder", State: StationStalled, StateWhy: "no recent activity"}})
	visible, hidden := BuildHealthProblems(model)
	if len(visible) != 1 || len(hidden) != 0 {
		t.Fatalf("station rows = %#v %#v", visible, hidden)
	}
	row := visible[0]
	if row.Name != "team/coder" || row.State != string(ProblemSeatStalled) || !strings.Contains(row.Detail, "no recent activity") {
		t.Fatalf("station row = %#v", row)
	}
}

// Equal-severity problem kinds kept builder order instead of name order.
func buildHealthProblemsOrdersEqualSeverityByName(t *testing.T) {
	model := healthProblemsFixture(nil, []Station{
		{Session: "zeta", Handle: "worker", State: StationModelError, StateWhy: "model stopped"},
		{Session: "alpha", Handle: "worker", State: StationLimit, Now: []string{"card-1"}},
	})
	visible, hidden := BuildHealthProblems(model)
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
