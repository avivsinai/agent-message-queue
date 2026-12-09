package board

import (
	"strings"
	"testing"
)

func roadmapSection(t *testing.T, model Model) string {
	t.Helper()
	var out strings.Builder
	if err := WriteLiveHTML(&out, model); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	start := strings.Index(html, `id="view-roadmap"`)
	if start < 0 {
		t.Fatal("separate Roadmap section is missing")
	}
	end := strings.Index(html[start:], `id="view-history"`)
	if end < 0 {
		t.Fatal("Roadmap has no next-view boundary")
	}
	return html[start : start+end]
}

func TestRoadmapColumnsAndAdditionalStates(t *testing.T) {
	set := &ProjectSet{Projects: []Project{
		{ProjectRecord: ProjectRecord{Pieces: []ProjectPiece{{State: "waiting_on_you"}, {State: "queued"}}}},
		{ProjectRecord: ProjectRecord{Pieces: []ProjectPiece{{State: "failed"}}}},
	}}
	columns := roadmapColumns(set)
	want := []string{"done", "with_reviewers", "being_built", "waiting_on_you", "not_started", "queued", "failed"}
	if len(columns) != len(want) || roadmapColspan(columns) != len(want)+1 {
		t.Fatalf("columns = %+v", columns)
	}
	for i, state := range want {
		if columns[i].State != state {
			t.Fatalf("columns = %+v", columns)
		}
	}
	if columns[1].Label != "PR open" || columns[5].Label != "Queued" || columns[6].Label != "Failed" {
		t.Fatalf("column labels = %+v", columns)
	}
}

func TestRoadmapHTMLUsesSourceAreasAndPieces(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Projects.Projects[0].Pieces[1].PRs = append(model.Projects.Projects[0].Pieces[1].PRs, ProjectPR{Ref: "example.docs#112"})
	completed := model.Projects.Projects[0].Pieces[0]
	completed.N, completed.Title, completed.State = 7, "Second finished example", "done"
	completed.PRs = []ProjectPR{}
	model.Projects.Projects[0].Pieces = append(model.Projects.Projects[0].Pieces, completed)
	html := roadmapSection(t, model)
	for _, wanted := range []string{
		"Pieces by state, one row per area.", "Assign ready work or move and finish active items below as the owner.",
		"Public &lt;examples&gt;", "repo core · lane DOCS", "no repo · no lane", "core-team",
		"#3 Prepare the example package", "waits on #2, T1", "example.docs#101",
		`href="https://example.invalid/pull/102" title="Open example.docs#102"`,
		">example.docs#102</span>", ">example.docs#105</span>",
		"Columns are piece states.", `role="region" aria-labelledby="heading-roadmap" tabindex="0"`,
		`scope="colgroup"`, `scope="row"`, "source pieces grouped by state",
	} {
		if !strings.Contains(html, wanted) {
			t.Errorf("Roadmap HTML lacks %q: %s", wanted, html)
		}
	}
	if strings.Contains(html, "/pull/112") || strings.Contains(html, "Open example.docs#112") {
		t.Fatal("a later URL-less PR replaced the usable link")
	}
	if strings.Count(html, `class="roadmap-area" scope="row"`) != 2 {
		t.Fatalf("area rows are not source-shaped: %s", html)
	}
	previous := -1
	for _, column := range []string{"Area", "Done", "PR open", "Being built", "Waiting on you", "Not started", "Failed"} {
		position := strings.Index(html, `scope="col">`+column+`</th>`)
		if position <= previous {
			t.Fatalf("roadmap column %s is out of order", column)
		}
		previous = position
	}
	if first, second := strings.Index(html, "#1 Publish reference docs"), strings.Index(html, "#7 Second finished example"); first < 0 || second < first {
		t.Fatal("piece order changed inside the done cell")
	}
	for _, unwanted := range []string{"tell the lead", "Owner:", "Next step", "Opened at", "Closed at", "<form", "data-action=", `scope="col">Open</th>`, `scope="col">Closed</th>`, "Public <examples>"} {
		if strings.Contains(html, unwanted) {
			t.Errorf("Roadmap HTML exposes %q", unwanted)
		}
	}
}

func TestRoadmapTextUsesSameSourceProjection(t *testing.T) {
	model := projectHTMLFixture(t)
	var text strings.Builder
	if err := WriteViewText(&text, model, "roadmap"); err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{
		"[Done] #1 Publish reference docs · example.docs#101",
		"[Not started] #3 Prepare the example package · waits on #2, T1",
		"no repo · no lane", roadmapFooter,
	} {
		if !strings.Contains(text.String(), wanted) {
			t.Errorf("Roadmap text lacks %q: %s", wanted, text.String())
		}
	}
}

func TestRoadmapAreaTitleFallsBackToKey(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Projects.Projects[0].Areas[0].Title = ""
	html := roadmapSection(t, model)
	_, area, found := strings.Cut(html, `<th class="roadmap-area" scope="row">`)
	if !found {
		t.Fatal("Roadmap area row is missing")
	}
	area, _, _ = strings.Cut(area, "</th>")
	if !strings.Contains(area, "<span>core</span>") || strings.Contains(area, "<span>Core documentation</span>") {
		t.Fatalf("area title did not fall back to its key: %s", area)
	}
	var text strings.Builder
	if err := WriteViewText(&text, model, "roadmap"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "  core (repo core · lane DOCS)\n") {
		t.Fatalf("Roadmap text did not use the area key: %s", text.String())
	}
}

const roadmapFooter = "Columns are piece states. AMQ records no live, staging or release batch, so those are not shown."

func TestRoadmapFooterUsesAMQ(t *testing.T) {
	model := projectHTMLFixture(t)
	html := roadmapSection(t, model)
	if !strings.Contains(html, `<p class="roadmap-foot">`+roadmapFooter+"</p>") {
		t.Fatalf("Roadmap HTML footer lacks AMQ's source message: %s", html)
	}
	var text strings.Builder
	if err := WriteViewText(&text, model, "roadmap"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(text.String(), roadmapFooter+"\n") {
		t.Fatalf("Roadmap text footer lacks AMQ's source message: %s", text.String())
	}
}

func TestRoadmapWhyRetainsSourceAreas(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Projects.Projects[0].Why = "The latest record is incomplete."
	html := roadmapSection(t, model)
	if !strings.Contains(html, "The latest record is incomplete.") || strings.Count(html, `class="roadmap-area" scope="row"`) != 2 {
		t.Fatalf("valid why hid source areas: %s", html)
	}
	var text strings.Builder
	if err := WriteViewText(&text, model, "roadmap"); err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{"The latest record is incomplete.", "[Done] #1 Publish reference docs", "Examples catalog"} {
		if !strings.Contains(text.String(), wanted) {
			t.Errorf("Roadmap why text lacks %q: %s", wanted, text.String())
		}
	}
}

func TestRoadmapJoinsConfiguredPageChoice(t *testing.T) {
	model := projectHTMLFixture(t)
	model.Config = Config{Pages: []string{"projects", "roadmap", "history"}, LandingView: "roadmap"}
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
	if !strings.Contains(out.String(), `data-default-view="roadmap"`) || !strings.Contains(out.String(), `data-view="roadmap"`) {
		t.Fatal("configured Roadmap view was not rendered")
	}
}

func TestRoadmapAvailabilityAndInvalidRecords(t *testing.T) {
	for _, tc := range []struct{ state, code, wanted string }{
		{state: "empty", wanted: "No projects are configured."},
		{state: "ready", wanted: "No projects are configured."},
		{state: "unavailable", code: "root_unavailable", wanted: "The project records cannot be read (root_unavailable)."},
	} {
		sourceModel := Model{Projects: emptyProjectSet(tc.state, tc.code)}
		html := roadmapSection(t, sourceModel)
		if !strings.Contains(html, tc.wanted) {
			t.Errorf("%s Roadmap lacks %q", tc.state, tc.wanted)
		}
		if strings.Contains(html, "Roadmap unavailable (") || strings.Contains(html, "Reason codes:") {
			t.Errorf("%s Roadmap hides the source failure sentence", tc.state)
		}
		var text strings.Builder
		if err := WriteViewText(&text, sourceModel, "roadmap"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text.String(), tc.wanted) {
			t.Errorf("%s Roadmap text lacks %q: %s", tc.state, tc.wanted, text.String())
		}
	}
	model := projectHTMLFixture(t)
	model.Projects.Projects = model.Projects.Projects[:1]
	model.Projects.Projects[0].ErrorCode = "invalid_record"
	model.Projects.Projects[0].Title = ""
	model.Projects.Projects[0].Why = "The project record is unavailable (invalid_record)."
	model.Projects.Projects[0].Pieces = []ProjectPiece{}
	html := roadmapSection(t, model)
	if !strings.Contains(html, ">alpha<span class=\"roadmap-why\">") || !strings.Contains(html, "invalid_record") || strings.Contains(html, `class="roadmap-area"`) {
		t.Fatalf("invalid record was not reported without fake areas: %s", html)
	}
	if strings.Contains(html, "Nothing on the roadmap yet") {
		t.Fatal("an unreadable record is not a validated empty roadmap")
	}
}
