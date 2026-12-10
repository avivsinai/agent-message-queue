package board

import (
	"strings"
	"testing"
)

func projectHTMLFixture(t *testing.T, custom ...ProjectRecord) Model {
	t.Helper()
	fixture := newProjectTestStore(t)
	if err := fixture.store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	fixture.makeDirectory(t)
	record := fixtureProjectRecord("alpha")
	record.Title = "Public <examples>"
	record.Status = "paused"
	record.Pieces[0], record.Pieces[1] = record.Pieces[1], record.Pieces[0]
	records := []ProjectRecord{record, {
		SchemaVersion: 1, Key: "reference", Title: "Reference workspace", Status: "done",
		UpdatedAt: "2026-12-08", Areas: []ProjectArea{}, Pieces: []ProjectPiece{}, Tasks: []ProjectTask{},
	}}
	if len(custom) > 0 {
		records = custom
	}
	for _, record := range records {
		fixture.writeRecord(t, record)
	}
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
	model.Project, model.Dir = "", ""
	if err := state.FillModel(t.Context(), &model, true); err != nil {
		t.Fatal(err)
	}
	state.AttachProjects(t.Context(), &model)
	if model.Projects == nil || model.Projects.State != "ready" || len(model.Projects.Projects) != len(records) {
		t.Fatalf("preview project set: %+v", model.Projects)
	}
	return model
}

func projectHTMLSection(t *testing.T, model Model) string {
	t.Helper()
	var out strings.Builder
	if err := WriteLiveHTML(&out, model); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	const marker = `<section class="view view-projects"`
	start := strings.Index(html, marker)
	if start < 0 {
		t.Fatalf("Projects section is missing: %s", html)
	}
	end := strings.Index(html[start+len(marker):], `<section class="view view-roadmap"`)
	if end < 0 {
		end = strings.Index(html[start+len(marker):], `id="view-history"`)
	}
	if end < 0 {
		end = strings.Index(html[start+len(marker):], "</main>")
		if end < 0 {
			t.Fatal("Projects section has no closing boundary")
		}
	}
	return html[start : start+len(marker)+end]
}

func TestProjectsHTMLRendersTheSourceRecord(t *testing.T) {
	html := projectHTMLSection(t, projectHTMLFixture(t))
	for _, wanted := range []string{
		"Projects are the work, repos are the code, areas join them. Each piece is usually one PR.",
		"Public &lt;examples&gt;", "Paused. 1 of 6 pieces done", "Lead lane: CORE",
		"repo core · lane DOCS", "no repo · no lane", "Team</span>", "core-team",
		"No team works in this repo.", "Your tasks: T1 Review example draft (started)",
		"#2 Review public examples · PR open", `href="https://example.invalid/pull/102"`,
		"#3 Prepare the example package · waits on #2, T1", "#4 Check an example failure · failed",
		"Done. No pieces yet", "No project record yet. The lead adds them.",
		"Teams outside every project area", "outside-team", "Projects are the work",
	} {
		if !strings.Contains(html, wanted) {
			t.Errorf("Projects HTML lacks %q: %s", wanted, html)
		}
	}
	for _, state := range []string{"done", "with_reviewers", "being_built", "waiting_on_you", "not_started", "failed"} {
		if !strings.Contains(html, `projects-s-`+state) {
			t.Errorf("piece state %s has no chip", state)
		}
	}
	second, first := strings.Index(html, "#2 Review public examples"), strings.Index(html, "#1 Publish reference docs")
	if first < 0 || second < 0 || second > first {
		t.Fatal("project piece order was not preserved")
	}
	for _, unwanted := range []string{"Public <examples>", "Owner:", "Next step", "Opened at", "Closed at", "Companion state", "<form", "data-action="} {
		if strings.Contains(html, unwanted) {
			t.Errorf("Projects HTML exposes %q", unwanted)
		}
	}
}

func projectHTMLCard(t *testing.T, html, key string) string {
	t.Helper()
	start := strings.Index(html, `data-project-id="`+key+`"`)
	if start < 0 {
		t.Fatalf("project card %q is missing", key)
	}
	end := strings.Index(html[start:], "</section>")
	if end < 0 {
		t.Fatalf("project card %q has no end", key)
	}
	return html[start : start+end]
}

func TestProjectsHTMLNewestPRWithURLHasATitle(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Projects.Projects[0].Pieces[1].PRs = append(model.Projects.Projects[0].Pieces[1].PRs,
		ProjectPR{Ref: "example.docs#112"})
	html := projectHTMLSection(t, model)
	wanted := `href="https://example.invalid/pull/101" title="Open example.docs#101"`
	if !strings.Contains(html, wanted) {
		t.Fatalf("URL-less later PR hid the newest usable PR: %s", html)
	}
	if strings.Contains(html, "/pull/112") {
		t.Fatal("a PR without a URL became a link")
	}
}

func TestProjectsHTMLKeepsAreasTeamsAndPiecesInTheirCard(t *testing.T) {
	model := projectHTMLFixture(t)
	fixture := newProjectTestStore(t)
	fixture.makeDirectory(t)
	betaRecord := fixtureProjectRecord("beta")
	betaRecord.Title = "Separate workspace"
	betaRecord.Areas = []ProjectArea{{Key: "secondary", Title: "Separate area", Repo: fixtureTextPointer("other")}}
	betaRecord.Pieces = []ProjectPiece{{N: 7, Area: "secondary", Title: "Separate example piece", State: "being_built", PRs: []ProjectPR{}, Waits: []ProjectWait{}}}
	fixture.writeRecord(t, betaRecord)
	fixture.write(t, projectTeamsFile, `{"schema_version":1,"teams":[{"team":"separate-team","repo_key":"other"}]}`)
	var betaModel Model
	fixture.store.AttachProjects(t.Context(), &betaModel)
	model.Projects.Projects = append(model.Projects.Projects, betaModel.Projects.Projects[0])
	model.Projects.Teams = append(model.Projects.Teams, betaModel.Projects.Teams...)
	alpha := projectHTMLCard(t, projectHTMLSection(t, model), "alpha")
	beta := projectHTMLCard(t, projectHTMLSection(t, model), "beta")
	for _, text := range []string{"Publish reference docs", "Core documentation"} {
		if strings.Contains(beta, text) {
			t.Errorf("alpha content %q moved into beta: %s", text, beta)
		}
		if !strings.Contains(alpha, text) {
			t.Errorf("alpha lacks %q", text)
		}
	}
	if strings.Contains(beta, "/pull/101") || !strings.Contains(alpha, "/pull/101") {
		t.Fatal("piece PR moved between project cards")
	}
	area := model.Projects.Projects[0].Areas[0]
	repo := *area.Repo
	model.Projects.Teams = append(model.Projects.Teams, ProjectTeam{Team: "area-team", RepoKey: repo})
	model.Projects.teamsByRepo = nil
	html := projectHTMLSection(t, model)
	if link := `<a class="tag" href="#team/area-team">area-team</a>`; !strings.Contains(projectHTMLCard(t, html, "alpha"), link) {
		t.Errorf("area repo lacks its linked team %q", link)
	}
	if strings.Contains(projectHTMLCard(t, html, "beta"), "area-team") {
		t.Error("area team moved into another card")
	}
}

func TestProjectsHTMLWhyRetainsAreas(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Projects.Projects[0].Why = "The latest project record needs attention."
	html := projectHTMLCard(t, projectHTMLSection(t, model), "alpha")
	for _, wanted := range []string{"The latest project record needs attention.", "Core documentation", "#1 Publish reference docs", "Your tasks: T1"} {
		if !strings.Contains(html, wanted) {
			t.Errorf("valid why hid %q: %s", wanted, html)
		}
	}
}

func TestProjectsHTMLNoLeadHasNoLeadLine(t *testing.T) {
	model := projectHTMLFixture(t, ProjectRecord{
		SchemaVersion: 1, Key: "no-lead", Title: "Public workspace", Recorded: true,
		UpdatedAt: "2026-12-08", Areas: []ProjectArea{{Key: "docs", Title: "Documentation"}},
		Pieces: []ProjectPiece{{N: 1, Area: "docs", Title: "Draft a short guide", State: "being_built", PRs: []ProjectPR{}, Waits: []ProjectWait{}}}, Tasks: []ProjectTask{},
	})
	if strings.Contains(projectHTMLSection(t, model), "Lead lane:") {
		t.Fatal("a missing lead produced a lead line")
	}
}

func TestProjectsHTMLAreaTitleFallsBackToKey(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Projects.Projects[0].Areas[1].Title = ""
	if !strings.Contains(projectHTMLCard(t, projectHTMLSection(t, model), "alpha"), ">catalog</div>") {
		t.Fatal("an area without a title did not show its key")
	}
}

func TestProjectsHTMLRecordedEmptyPiecesShowGuidance(t *testing.T) {
	model := projectHTMLFixture(t, ProjectRecord{
		SchemaVersion: 1, Key: "empty", Title: "Recorded workspace", Recorded: true,
		UpdatedAt: "2026-12-08", Areas: []ProjectArea{{Key: "docs", Title: "Documentation"}}, Pieces: []ProjectPiece{}, Tasks: []ProjectTask{},
	})
	html := projectHTMLCard(t, projectHTMLSection(t, model), "empty")
	if !strings.Contains(html, "No pieces recorded. The lead adds them.") || strings.Contains(html, "No project record yet.") {
		t.Fatalf("a recorded empty piece list has the wrong guidance: %s", html)
	}
}

func TestProjectsHTMLErrorMakesOutsideTeamsUnknown(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Projects.Projects[0].ErrorCode = "invalid_record"
	model.Projects.Projects[0].Why = "The project record is unavailable."
	model.Projects.Projects[0].Areas = []ProjectArea{}
	html := projectHTMLSection(t, model)
	if !strings.Contains(html, "Teams outside every project area: unknown while a project cannot be read.") || strings.Contains(html, ">outside-team</span>") {
		t.Fatalf("card error did not make outside teams unknown: %s", html)
	}
	for _, wanted := range []string{"Reference workspace", "No project record yet. The lead adds them."} {
		if !strings.Contains(html, wanted) {
			t.Errorf("card error hid unrelated record %q", wanted)
		}
	}
	var text strings.Builder
	if err := WriteViewText(&text, model, "projects"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "Teams outside every project area: unknown while a project cannot be read.") {
		t.Fatalf("card error made unknown teams look recorded: %s", text.String())
	}
}

func TestProjectsHTMLDistinguishesMissingAndEmptyTeams(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Projects.TeamsRecorded = false
	missing := projectHTMLSection(t, model)
	if !strings.Contains(missing, "Teams: not recorded") || strings.Contains(missing, "Teams outside every project area") {
		t.Fatalf("missing teams are not explicit: %s", missing)
	}
	model.Projects.TeamsRecorded = true
	model.Projects.Teams = []ProjectTeam{}
	model.Projects.teamsByRepo = nil
	empty := projectHTMLSection(t, model)
	if strings.Count(empty, "No team works in this repo.") != 2 || strings.Contains(empty, "Teams: not recorded") {
		t.Fatalf("validated empty teams were presented as missing: %s", empty)
	}
}

func TestProjectsHTMLAvailabilityStates(t *testing.T) {
	for _, tc := range []struct{ state, code, wanted string }{
		{state: "empty", wanted: "No projects are configured."},
		{state: "ready", wanted: "No projects are configured."},
		{state: "unavailable", code: "manifest_read_failed", wanted: "The project records cannot be read (manifest_read_failed)."},
	} {
		model := Model{Projects: emptyProjectSet(tc.state, tc.code)}
		html := projectHTMLSection(t, model)
		if !strings.Contains(html, tc.wanted) {
			t.Errorf("%s HTML lacks %q: %s", tc.state, tc.wanted, html)
		}
		if strings.Contains(html, "Projects unavailable (") || strings.Contains(html, "Reason codes:") {
			t.Errorf("%s HTML replaces its why with machine codes: %s", tc.state, html)
		}
	}
}

func TestProjectsHTMLJoinsConfiguredPageChoice(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Config = Config{Pages: []string{"history", "projects", "sources"}, LandingView: "projects"}
	if err := validatePages(model.Config.Pages); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := WriteHTML(&out, model, ""); err != nil {
		t.Fatal(err)
	}
	_, nav, _ := strings.Cut(out.String(), `aria-label="Board views">`)
	nav, _, _ = strings.Cut(nav, "</nav>")
	at := -1
	for _, id := range model.Config.Pages {
		next := strings.Index(nav, `data-view-link="`+id+`"`)
		if next <= at {
			t.Fatalf("%s missing or out of page-choice order", id)
		}
		at = next
	}
	if !strings.Contains(out.String(), `data-view="projects"`) {
		t.Fatal("configured Projects view was not rendered")
	}
}

func TestProjectHTMLFailureDoesNotInventZeroes(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Projects.Projects = model.Projects.Projects[:1]
	model.Projects.Projects[0].ErrorCode = "invalid_record"
	model.Projects.Projects[0].Why = "The project record is unavailable (invalid_record)."
	model.Projects.Projects[0].Title = ""
	model.Projects.Projects[0].Pieces = []ProjectPiece{}
	html := projectHTMLSection(t, model)
	for _, unwanted := range []string{"No pieces yet", "No pieces recorded", "Your tasks:"} {
		if strings.Contains(html, unwanted) {
			t.Errorf("an unreadable record invents %q: %s", unwanted, html)
		}
	}
	for _, wanted := range []string{">alpha</h2>", ">Unavailable</span>", "invalid_record", "The project record is unavailable"} {
		if !strings.Contains(html, wanted) {
			t.Errorf("record failure lacks %q: %s", wanted, html)
		}
	}
}
