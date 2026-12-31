package board

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestModelHistoryExplainsUnattributedDeliveries(t *testing.T) {
	state, created := modelHistoryFixture(t)
	for index, actor := range []string{"unrecorded-1", "unrecorded-2"} {
		task := "t-undeclared-" + actor
		modelHistoryEvent(t, &state, created, "d-undeclared-"+actor, "alpha", actor, "handoff", 10+index,
			modelHistoryDelivery(task, strings.Repeat([]string{"a", "b"}[index], 40), "S"))
	}
	history, err := state.ModelHistory(created, created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Report.Models) != 0 {
		t.Fatalf("unattributed rows entered model rates: %#v", history.Report.Models)
	}
	const note = "2 delivered tasks without an observed or declared model (seat_not_declared)"
	if history.Report.Unattributed == nil || history.Report.Unattributed.DeliveredTasks != 2 ||
		history.Report.Unattributed.Reasons["seat_not_declared"] != 2 {
		t.Fatalf("unattributed count = %#v", history.Report.Unattributed)
	}
	found := false
	for _, candidate := range history.Report.Notes {
		found = found || candidate == note
	}
	if !found {
		t.Fatalf("unattributed notes = %#v", history.Report.Notes)
	}
	model := Model{Models: &history.Report}
	html := modelsSection(t, model)
	if !strings.Contains(html, note) || !strings.Contains(html, "No attributed model rows in this window.") {
		t.Fatal("Models page hides recorded but unattributed work")
	}
	var text strings.Builder
	if err := WriteModelsText(&text, model); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(history.Report)
	if err != nil {
		t.Fatal(err)
	}
	for _, face := range []string{text.String(), string(encoded)} {
		if !strings.Contains(face, note) {
			t.Errorf("report face lacks %q", note)
		}
	}
}

func TestProjectSummaryAttachesModelHistory(t *testing.T) {
	state, created, expected := populatedModelHistory(t)
	until := created.Add(90 * time.Minute)
	model := state.ProjectSummary(state.Input.Config, until, "fixture", Freshness{})
	if model.Models == nil || !model.Models.Window.Until.Equal(until) {
		t.Fatal("board projection has no model-quality report")
	}
	if len(model.Models.Models) != len(expected.Report.Models) {
		t.Fatalf("projected model report = %#v", model.Models)
	}
	if !model.Models.Window.Since.Equal(until.Add(-modelReportWindow)) {
		t.Fatalf("report window = %v", model.Models.Window)
	}
	checked := state.ProjectCheck(state.Input.Config, until, Freshness{})
	if checked.Models != nil {
		t.Fatal("floor-only projection collected model history")
	}
}
