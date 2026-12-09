package board

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSelectedProjectsLoadsSourceRecords(t *testing.T) {
	fixture := newProjectTestStore(t)
	if err := fixture.store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	fixture.makeDirectory(t)
	record := fixtureProjectRecord("alpha")
	record.Status = "paused"
	fixture.writeRecord(t, record)
	state, err := fixture.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	state, err = fixture.store.CommitState(t.Context(), Acquisition{ProjectID: state.ProjectID, Input: state.Input})
	if err != nil {
		t.Fatal(err)
	}
	state, err = fixture.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.Project(DefaultConfig(), state.PublishedAt, "test")
	view, err := SelectView(t.Context(), "projects", state, &model, false)
	if err != nil {
		t.Fatal(err)
	}
	if model.Projects == nil || model.Projects.State != "ready" || len(model.Projects.Projects) != 1 {
		t.Fatalf("prepared project set = %+v", model.Projects)
	}
	var text strings.Builder
	if err := view.WriteText(&text, model); err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{
		"Paused. 1 of 6 pieces done", "Lead lane: CORE", "#1 Publish reference docs · done",
		"#3 Prepare the example package · waits on #2, T1", "repo core · lane DOCS", "no repo · no lane",
		"Team: core-team", "No team works in this repo.", "Your tasks: T1 Review example draft (started)",
		"Teams outside every project area: outside-team",
	} {
		if !strings.Contains(text.String(), wanted) {
			t.Errorf("project text lacks %q: %s", wanted, text.String())
		}
	}
	for _, unwanted := range []string{"Next step", "Owner:", "Updated at:", "Companion state:"} {
		if strings.Contains(text.String(), unwanted) {
			t.Errorf("project text exposes %q", unwanted)
		}
	}
	data, err := json.Marshal(view.JSONFields(model))
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{
		`"view":"projects"`, `"key":"alpha"`, `"areas"`, `"pieces"`, `"tasks"`,
		`"prs"`, `"url"`, `"waits"`, `"state_labels"`, `"with_reviewers":"PR open"`,
		`"teams"`, `"teams_recorded":true`, `"error_codes":[]`,
	} {
		if !strings.Contains(string(data), wanted) {
			t.Errorf("machine view lacks %q: %s", wanted, data)
		}
	}
	for _, unwanted := range []string{`"owner"`, `"roadmap"`, `"opened_at"`, `"closed_at"`, `"next_step_id"`} {
		if strings.Contains(string(data), unwanted) {
			t.Errorf("machine view exposes %q", unwanted)
		}
	}
}

func TestProjectTextDistinguishesAbsentAndEmpty(t *testing.T) {
	for _, tc := range []struct{ state, wanted string }{
		{state: "empty", wanted: "No projects. The optional companion directory is absent."},
		{state: "ready", wanted: "No projects are configured."},
	} {
		var out strings.Builder
		if err := WriteViewText(&out, Model{Projects: emptyProjectSet(tc.state)}, "projects"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tc.wanted) {
			t.Errorf("%s text = %q", tc.state, out.String())
		}
	}
}

func TestProjectWhyRetainsAreasPiecesAndTasks(t *testing.T) {
	fixture := newProjectTestStore(t)
	fixture.makeDirectory(t)
	record := fixtureProjectRecord("alpha")
	record.Why = "The latest record is incomplete."
	fixture.writeRecord(t, record)
	model := Model{}
	fixture.store.AttachProjects(t.Context(), &model)
	if len(model.Projects.Projects[0].Areas) != 2 || model.Projects.Projects[0].ErrorCode != "" {
		t.Fatalf("why discarded source areas: %+v", model.Projects)
	}
	var text strings.Builder
	if err := WriteViewText(&text, model, "projects"); err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{record.Why, "Core documentation", "Examples catalog", "#1 Publish reference docs", "Your tasks: T1"} {
		if !strings.Contains(text.String(), wanted) {
			t.Errorf("why text lacks %q: %s", wanted, text.String())
		}
	}
}

func TestProjectRecordFailureIsKeyedAndLocal(t *testing.T) {
	fixture := newProjectTestStore(t)
	fixture.makeDirectory(t)
	record := fixtureProjectRecord("alpha")
	record.Tasks[0].Status = "done"
	fixture.writeRecord(t, record)
	model := healthFixture(time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC))
	before := len(model.Inbox.Items)
	fixture.store.AttachProjects(t.Context(), &model)
	requireProjectRefusal(t, model.Projects, "invalid_record")
	if len(model.Inbox.Items) != before {
		t.Fatal("a project read failure changed unrelated model data")
	}
	var text strings.Builder
	if err := WriteViewText(&text, model, "projects"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "alpha") || !strings.Contains(text.String(), "unavailable") ||
		!strings.Contains(text.String(), "invalid_record") || strings.Contains(text.String(), fixture.base) ||
		strings.Contains(text.String(), "Public documentation") {
		t.Fatalf("keyed record failure = %s", text.String())
	}
}
