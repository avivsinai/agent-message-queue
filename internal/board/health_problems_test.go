package board

import (
	"strings"
	"testing"
	"time"
)

func TestBuildHealthProblems(t *testing.T) {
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
		wantDot     int
		wantState   string
		wantDetail  string
	}{
		{name: "none"},
		{name: "exactly five", sources: failed("a", "b", "c", "d", "e"), wantVisible: 5, wantDot: 1},
		{name: "six keeps one hidden", sources: failed("f", "e", "d", "c", "b", "a"), wantVisible: 5, wantHidden: 1, wantDot: 1},
		{name: "partly read enabled source", sources: []SourceView{{Name: "usage", Status: StatusOK, Partial: true, Coverage: Coverage{Detail: "one file unread"}}}, wantVisible: 1, wantDot: 1, wantState: "partial", wantDetail: "one file unread"},
		{name: "disabled partial source", sources: []SourceView{{Name: "usage", Status: StatusDisabled, Partial: true}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			model := healthProblemsFixture(row.sources, nil)
			visible, hidden, needsLook := BuildHealthProblems(model)
			if len(visible) != row.wantVisible || len(hidden) != row.wantHidden {
				t.Fatalf("visible/hidden = %d/%d, want %d/%d: %#v %#v", len(visible), len(hidden), row.wantVisible, row.wantHidden, visible, hidden)
			}
			if needsLook != row.wantDot {
				t.Fatalf("needsLook = %d, want %d", needsLook, row.wantDot)
			}
			if row.wantState != "" && visible[0].State != row.wantState {
				t.Fatalf("state = %q, want %q", visible[0].State, row.wantState)
			}
			if row.wantDetail != "" && visible[0].Detail != row.wantDetail {
				t.Fatalf("detail = %q, want %q", visible[0].Detail, row.wantDetail)
			}
			if names := healthProblemNames(append(append([]HealthProblem{}, visible...), hidden...)); !healthProblemNamesSorted(names) {
				t.Fatalf("tied source problems are not stable: %v", names)
			}
		})
	}
}

func TestBuildHealthProblemsUsesStationFieldsAndNeedsLookMeaning(t *testing.T) {
	model := healthProblemsFixture(nil, []Station{{Session: "team", Handle: "coder", State: StationStalled, StateWhy: "no recent activity"}})
	visible, hidden, needsLook := BuildHealthProblems(model)
	if len(visible) != 1 || len(hidden) != 0 {
		t.Fatalf("station rows = %#v %#v", visible, hidden)
	}
	row := visible[0]
	if row.Name != "team/coder" || row.State != string(ProblemSeatStalled) || !strings.Contains(row.Detail, "no recent activity") {
		t.Fatalf("station row = %#v", row)
	}
	want := 0
	if healthNeedsLook(model) {
		want = 1
	}
	if needsLook != want {
		t.Fatalf("needsLook = %d, healthNeedsLook conversion = %d", needsLook, want)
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
