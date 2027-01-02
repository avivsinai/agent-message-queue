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
	start := strings.Index(html, `id="usage-models"`)
	if start < 0 {
		t.Fatal("Usage Models section is missing")
	}
	end := strings.Index(html[start:], `</section>`)
	if end < 0 {
		t.Fatal("Models has no section boundary")
	}
	return html[start : start+end]
}

func TestModelsHTMLUsesFrozenJSONContract(t *testing.T) {
	fixture := modelsFixture(t)
	html := modelsSection(t, fixture)
	for _, wanted := range []string{
		"Delivery outcomes and cost by model, team and task size",
		"Model history is complete.", "Unmatched messages: 4%",
		"example/large", "team alpha · size all", "n=24 delivered",
		"20 of 24 confirmed", "4 declared unconfirmed", "Brief changes",
		">58.3%</strong>", "n=24 (0 awaiting review) · 14 passed first", ">1.6 rounds</strong>", ">2 rounds</strong>",
		">4.2%</strong>", "n=24 (0 awaiting review) · 1 takeover", ">8.3%</strong>", "n=24 (0 awaiting review) · 2 escapes",
		"n=24 (0 awaiting review) · 1 false done", ">$1.85</strong>", "lower bound · some turns unpriced",
		"example/small", ">100%</strong>", ">1 round</strong>", ">0%</strong>", ">$0.42</strong>",
		"X1</span> Tests missing or weak", "7 findings", "t-example-3",
		`title="fedcba9876543210fedcba9876543210fedcba98">fedcba987654</span>`,
		"fix · med severity", "in brief · team alpha · repo example-repo",
		"not in brief · team alpha · repo example-repo", "repo unavailable",
		"X6</span> Security or guard gap", "No tagged findings.",
	} {
		if !strings.Contains(html, wanted) {
			t.Errorf("Models HTML lacks %q", wanted)
		}
	}
	// The window is one grey foot line in page words, never an ISO or UTC stamp.
	window := fixture.Models.Window
	foot := `<p class="usage-foot">` + window.Since.Local().Format("Jan 2, 2006") + " – " + window.Until.Local().Format("Jan 2, 2006") + ". Model history is complete. Unmatched messages: 4%.</p>"
	if !strings.Contains(html, foot) || strings.Contains(html, "UTC") || strings.Contains(html, "usage-models-window") {
		t.Errorf("Models window is not one plain foot line %q", foot)
	}
	if strings.Contains(html, "/path/to/example-repo") {
		t.Fatal("Models HTML exposes a machine-local repository path")
	}
	if strings.Contains(html, "window.covered and window.unknown_code") {
		t.Fatal("Models HTML renders obsolete fixture contract text as diagnostics")
	}
	_, idle, found := strings.Cut(html, "example/idle")
	if !found {
		t.Fatal("idle model is missing")
	}
	if got := strings.Count(idle, ">unavailable</strong>"); got != 6 {
		t.Fatalf("idle model has %d unavailable metrics, want 6: %s", got, idle)
	}
	if strings.Contains(idle, ">0%</strong>") || !strings.Contains(idle, ">n=0 (0 awaiting review)</span>") {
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
		"Attribution: 20 of 24 confirmed (4 declared unconfirmed)",
		"First pass: 58.3% (n=24 (0 awaiting review) · 14 passed first)",
		"Rework: 1.6 rounds (n=24 (0 awaiting review))",
		"Brief changes: 2 rounds",
		"Cost per accepted task: $1.85 (lower bound · some turns unpriced)",
		"X1 Tests missing or weak: 7 findings",
		"t-example-3 · fedcba987654 · fix · med severity · in brief · team alpha · repo example-repo",
		"First pass: unavailable (n=0 (0 awaiting review))", "Cost per accepted task: unavailable",
		"Takeover: 0% (n=3 (0 awaiting review) · 0 takeover)",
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
	if len(fields) != 2 || fields["view"] != "models" || fields["models"] != model.Models {
		t.Errorf("selected Models JSON must nest the report: %#v", fields)
	}
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{
		`"first_pass":null`, `"usd":null`, `"repo":"example-repo"`,
		`"confirmed_n":20`, `"declared_unconfirmed_n":4`, `"brief_changed_rounds":2`, `"brief_changed_rejected":1`,
		`"lead_verdict":"fix"`, `"sev":"med"`, `"in_brief":true`,
	} {
		if !strings.Contains(string(data), wanted) {
			t.Errorf("selected Models JSON lacks %s", wanted)
		}
	}
	if strings.Contains(string(data), "/path/to/example-repo") {
		t.Fatal("selected Models JSON exposes a machine-local repository path")
	}
	modelData, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(modelData), `"repo":"example-repo"`) || strings.Contains(string(modelData), "/path/to/example-repo") {
		t.Fatal("model.json does not use the repository label")
	}
}

func TestModelsJSONNeverEmitsNullLists(t *testing.T) {
	report := ModelsReport{Models: []ModelQuality{{Tagged: []ModelMiss{{}}}, {Tagged: nil}}}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{`"models":null`, `"tagged":null`, `"examples":null`} {
		if strings.Contains(string(data), unwanted) {
			t.Errorf("Models JSON contains %s: %s", unwanted, data)
		}
	}
	for _, wanted := range []string{`"models":[`, `"tagged":[`, `"examples":[]`} {
		if !strings.Contains(string(data), wanted) {
			t.Errorf("Models JSON lacks %s: %s", wanted, data)
		}
	}
	report.Models = nil
	data, err = json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"models":[]`) {
		t.Fatalf("nil model list did not become an empty array: %s", data)
	}
}

func TestModelsReportsCoverageAndMissingData(t *testing.T) {
	model := modelsFixture(t)
	model.Models.Window.Covered = false
	model.Models.Window.UnknownCode = "history_gap"
	html := modelsSection(t, model)
	if !strings.Contains(html, "Some model history is missing.") || strings.Contains(html, "history_gap") {
		t.Fatal("Models HTML does not say in plain words that history is missing, or shows the raw reason code")
	}

	html = modelsSection(t, Model{})
	// The empty state is the group's grey row, not a padded empty block.
	if !strings.Contains(html, `<div class="usage-none usage-models-empty" data-availability="not_recorded">Model metrics are not recorded in this snapshot.`) || strings.Contains(html, `class="empty`) {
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

func TestModelsAttributionUnknown(t *testing.T) {
	for _, test := range []struct {
		name, want, unexpected string
		missing                bool
	}{
		{name: "missing", want: "attribution not recorded", unexpected: "0 of 24 confirmed", missing: true},
		{name: "inconsistent", want: "attribution unknown", unexpected: "21 of 24 confirmed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := modelsFixture(t)
			row := &model.Models.Models[0]
			if test.missing {
				row.ConfirmedN = nil
			} else {
				confirmed := 21
				row.ConfirmedN = &confirmed
			}
			html := modelsSection(t, model)
			if !strings.Contains(html, test.want) || strings.Contains(html, test.unexpected) {
				t.Errorf("attribution HTML lacks %q or contains %q", test.want, test.unexpected)
			}
			var text strings.Builder
			if err := WriteViewText(&text, model, "models"); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text.String(), "Attribution: "+test.want) || strings.Contains(text.String(), test.unexpected) {
				t.Errorf("attribution text = %s", text.String())
			}
			if test.missing {
				data, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(data), `"confirmed_n":null`) {
					t.Errorf("missing attribution JSON = %s", data)
				}
			}
		})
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
