package board

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func modelsFixture(t *testing.T) Model {
	t.Helper()
	data, err := os.ReadFile("testdata/models.json")
	if err != nil {
		t.Fatal(err)
	}
	var report ModelsReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	return Model{Models: &report}
}

func modelsSection(t *testing.T, model Model) string {
	t.Helper()
	var out strings.Builder
	if err := WriteLiveHTML(&out, model); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	start := strings.Index(html, `id="view-models"`)
	if start < 0 {
		t.Fatal("separate Models section is missing")
	}
	end := strings.Index(html[start:], `id="view-requests"`)
	if end < 0 {
		t.Fatal("Models has no next-view boundary")
	}
	return html[start : start+end]
}

func TestModelsHTMLUsesFrozenJSONContract(t *testing.T) {
	html := modelsSection(t, modelsFixture(t))
	for _, wanted := range []string{
		"Delivery outcomes and cost by model, team and task size",
		"2 Dec 2026 21:00 UTC", "9 Dec 2026 21:00 UTC",
		"Coverage: complete", "Unmatched messages: 4%",
		"example/large", "team alpha · size all", "n=24 delivered",
		">58.3%</strong>", "n=24 · 14 passed first", ">1.6 rounds</strong>",
		">4.2%</strong>", "n=24 · 1 takeover", ">8.3%</strong>", "n=24 · 2 escapes",
		"n=24 · 1 false done", ">$1.85</strong>", "lower bound · some turns unpriced",
		"example/small", ">100%</strong>", ">1 round</strong>", ">0%</strong>", ">$0.42</strong>",
		"X1</span> Tests missing or weak", "7 findings", "t-example-3",
		`title="fedcba9876543210fedcba9876543210fedcba98">fedcba987654</code>`,
		"fix · med severity", "in brief · team alpha · repo example-repo",
		"not in brief · team alpha · repo example-repo", "repo unavailable",
		"X6</span> Security or guard gap", "No tagged findings.",
	} {
		if !strings.Contains(html, wanted) {
			t.Errorf("Models HTML lacks %q", wanted)
		}
	}
	if strings.Contains(html, "/path/to/example-repo") {
		t.Fatal("Models HTML exposes a machine-local repository path")
	}
	_, idle, found := strings.Cut(html, "example/idle")
	if !found {
		t.Fatal("idle model is missing")
	}
	if got := strings.Count(idle, ">unavailable</strong>"); got != 6 {
		t.Fatalf("idle model has %d unavailable metrics, want 6: %s", got, idle)
	}
	if strings.Contains(idle, ">0%</strong>") || !strings.Contains(idle, ">n=0</span>") {
		t.Fatal("null rates became zero or lost their delivered-task count")
	}
}

func TestModelsTextAndJSONShareFixtureData(t *testing.T) {
	model := modelsFixture(t)
	var text strings.Builder
	if err := WriteViewText(&text, model, "models"); err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{
		"Window: 2 Dec 2026 21:00 UTC – 9 Dec 2026 21:00 UTC · coverage complete · unmatched 4%",
		"example/large (team alpha, size all)",
		"First pass: 58.3% (n=24 · 14 passed first)",
		"Rework: 1.6 rounds (n=24)",
		"Cost per accepted task: $1.85 (lower bound · some turns unpriced)",
		"X1 Tests missing or weak: 7 findings",
		"t-example-3 · fedcba987654 · fix · med severity · in brief · team alpha · repo example-repo",
		"First pass: unavailable (n=0)", "Cost per accepted task: unavailable",
		"Takeover: 0% (n=3 · 0 takeover)",
	} {
		if !strings.Contains(text.String(), wanted) {
			t.Errorf("Models text lacks %q", wanted)
		}
	}
	if strings.Contains(text.String(), "/path/to/example-repo") {
		t.Fatal("Models text exposes a machine-local repository path")
	}

	spec, err := boardViews.lookup("models")
	if err != nil {
		t.Fatal(err)
	}
	fields := spec.JSONFields(model)
	for _, key := range []string{"schema", "generated", "window", "unmatched_rate", "models"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("selected Models JSON lacks %q", key)
		}
	}
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{
		`"first_pass":null`, `"usd":null`, `"repo":"/path/to/example-repo"`,
		`"lead_verdict":"fix"`, `"sev":"med"`, `"in_brief":true`,
	} {
		if !strings.Contains(string(data), wanted) {
			t.Errorf("selected Models JSON lacks %s", wanted)
		}
	}
}

func TestModelsReportsCoverageAndMissingData(t *testing.T) {
	model := modelsFixture(t)
	model.Models.Window.Covered = false
	model.Models.Window.UnknownCode = "history_gap"
	html := modelsSection(t, model)
	if !strings.Contains(html, "Coverage: incomplete (history_gap)") {
		t.Fatal("Models HTML hides the window coverage reason")
	}

	html = modelsSection(t, Model{})
	if !strings.Contains(html, `data-availability="not_recorded">Model metrics are not recorded in this snapshot.`) {
		t.Fatal("Models HTML does not distinguish an unattached report")
	}
	var text strings.Builder
	if err := WriteViewText(&text, Model{}, "models"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "Model metrics are not recorded in this snapshot.\n") {
		t.Fatalf("missing Models report text = %q", text.String())
	}
}

func TestModelsEmptyWindow(t *testing.T) {
	model := modelsFixture(t)
	model.Models.Models = nil
	html := modelsSection(t, model)
	if !strings.Contains(html, "No model activity in this window.") {
		t.Fatal("Models HTML has no empty-window state")
	}
	var text strings.Builder
	if err := WriteViewText(&text, model, "models"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "No model activity in this window.") {
		t.Fatalf("Models text has no empty-window state: %q", text.String())
	}
}
