package board

import (
	"slices"
	"strings"
	"testing"
)

func TestRedesignShellRoutesAndRemovals(t *testing.T) {
	var out strings.Builder
	if err := WriteLiveHTML(&out, Model{}); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{
		`class="app"`, `id="sidebar"`, `New team`, `Needs you`, `Your teams`, `This Mac`,
		`href="#new-team"`, `href="#inbox"`, `href="#teams"`, `href="#work"`,
		`href="#rules"`, `href="#health"`, `href="#usage"`,
		`id="live"`, `id="live-fail"`, `Try again`,
		`data-view="new-team"`, `data-view="inbox"`, `data-view="teams"`,
		`data-view="work"`, `data-view="rules"`, `data-view="health"`, `data-view="usage"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("redesign shell does not contain %q", want)
		}
	}
	for _, unwanted := range []string{
		`id="refresh"`, `id="sidebar-refresh"`, `id="appearance"`, `What changed`,
		`href="#view-home"`, `href="#view-decisions"`, `href="#view-coders"`,
		`href="#view-floor"`, `href="#view-requests"`, `href="#view-projects"`,
		`href="#view-roadmap"`, `href="#view-history"`, `href="#view-sources"`,
		`data-view="home"`, `data-view="decisions"`, `data-view="coders"`,
		`data-view="floor"`, `data-view="requests"`, `data-view="projects"`,
		`data-view="roadmap"`, `data-view="history"`, `data-view="sources"`,
	} {
		if strings.Contains(html, unwanted) {
			t.Errorf("old board UI remains at %q", unwanted)
		}
	}
}

func TestRedesignKeepsDocumentedMachineViews(t *testing.T) {
	names := ViewNames()
	for _, name := range []string{
		"newteam", "inbox", "home", "decisions", "flow", "coders", "floor", "team",
		"cost", "status", "models", "requests", "orders", "instructions", "projects",
		"roadmap", "history", "sources", "next",
	} {
		if !slices.Contains(names, name) {
			t.Errorf("documented machine view %q was removed", name)
		}
	}
}
