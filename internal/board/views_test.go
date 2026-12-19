package board

import (
	"encoding/json"
	stdhtml "html"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestRegisteredViewAppearsOnEveryMachineFace(t *testing.T) {
	m := Model{Project: "registry example"}
	for _, v := range boardViews {
		var out strings.Builder
		if err := v.WriteText(&out, m); err != nil || out.Len() == 0 {
			t.Fatalf("%s text: %v", v.ID, err)
		}
		fields := v.JSONFields(m)
		if _, err := json.Marshal(fields); err != nil || fields["view"] != v.ID {
			t.Fatalf("%s JSON: %v", v.ID, err)
		}
	}
}

func TestConfiguredPageSetControlsHTMLAndKeepsMachineFaces(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"flow", "inbox", "orders"}, LandingView: "flow"}}
	m.Inbox.Items = make([]OwnerItem, 2)
	m.Orders = make([]StandingOrder, 2)
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	markup := withoutEmbeddedAssets(html)
	for _, want := range []string{
		`data-default-view="work"`, `class="brand" href="#inbox"`,
		`aria-label="Inbox, 2 waiting"`, `data-view="work"`, `data-view="inbox"`, `data-view="rules"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("configured page lacks %q", want)
		}
	}
	for _, id := range []string{"new-team", "teams", "usage", "health"} {
		if strings.Contains(markup, `data-view="`+id+`"`) {
			t.Errorf("unlisted HTML route %s remains rendered", id)
		}
	}
	for _, id := range []string{"floor", "cost", "history", "sources", "projects", "next"} {
		if _, err := SelectView(t.Context(), id, Snapshot{}, &m, true); err != nil {
			t.Errorf("page set hid machine face %s: %v", id, err)
		}
	}
	spec, err := SelectView(t.Context(), "home", Snapshot{}, &m, true)
	if err != nil || spec.JSONFields(m)["view"] != "home" {
		t.Fatalf("selected JSON does not use full registry: %+v, %v", spec.JSONFields(m), err)
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "flow"); err != nil || text.Len() == 0 {
		t.Fatalf("page set hid selected text: %v", err)
	}
}

func TestPageSetOmitsFlowHistoryLinks(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"flow"}}}
	m.Flow = []StageView{{ID: StageShipped, Title: "Shipped", Omitted: 2}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), `href="#view-history"`) {
		t.Error("Work links to removed History, including its older-shipped link")
	}
	assertNoDanglingFragments(t, out.String())
}

func TestPageSetOmitsInboxAttentionArrow(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"flow"}}, Inbox: Inbox{Items: make([]OwnerItem, 1)}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "1 item waits on you") || strings.Contains(out.String(), `class="attention-go"`) {
		t.Error("Work attention text must stay readable without an orphaned arrow")
	}
}

func TestNavigationUsesMeasuredStateAndCompleteIcons(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "Health dot", run: healthNavigationDotOnlyWithProblems},
		{name: "owner and seat evidence", run: navigationCountsUseRealOwnerAndSeatEvidence},
		{name: "icons for every route", run: navigationIconTemplatesCoverEveryHTMLRoute},
	} {
		t.Run(test.name, test.run)
	}
}

func TestPageShellLiveAndStaleStates(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "configured live header", run: configuredLiveHeader},
		{name: "stale notice precedes app", run: staleNoticePrecedesApp},
		{name: "server drawn stale switch", run: staleSwitchIsServerDrawn},
	} {
		t.Run(test.name, test.run)
	}
}

func healthNavigationDotOnlyWithProblems(t *testing.T) {
	m := healthFixture(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `class="state-dot"`) {
		t.Error("Health does not mark a problem that needs a look")
	}
	out.Reset()
	if err := WriteHTML(&out, Model{Sources: []SourceView{{Name: "amq", Status: StatusOK, Partial: true}}}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `class="state-dot"`) {
		t.Error("Health does not mark a partly read source")
	}
	out.Reset()
	if err := WriteHTML(&out, Model{}, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), `class="state-dot"`) {
		t.Error("Health marks a problem without evidence")
	}
}

func navigationCountsUseRealOwnerAndSeatEvidence(t *testing.T) {
	m := Model{Inbox: Inbox{Items: make([]OwnerItem, 2)}, Stations: []Station{
		{State: StationWorking}, {State: StationLimit}, {State: StationStalled}, {State: StationQuiet},
	}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{`aria-label="Inbox, 2 waiting"`, `aria-label="Teams, 2 agents need a look"`, `class="count is-warn">2</span>`} {
		if !strings.Contains(html, want) {
			t.Errorf("navigation lacks real count %q", want)
		}
	}
}

func TestPageSetHasNoDanglingFragmentLinks(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"flow", "inbox"}, LandingView: "flow"}}
	m.Inbox.Items = []OwnerItem{{ID: "q1", Title: "Question"}}
	m.Inbox.Decided = []DecidedRecord{{ID: "d1", Title: "Decided"}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	assertNoDanglingFragments(t, out.String())
}

func configuredLiveHeader(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"flow"}, LandingView: "flow"}}
	var out strings.Builder
	if err := WriteLiveHTML(&out, m); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"live", "live-text", "live-fail", "live-fail-text", "live-fail-age", "live-time", "menu-btn"} {
		if got := strings.Count(out.String(), `id="`+id+`"`); got != 1 {
			t.Errorf("live control %s appears %d times", id, got)
		}
	}
	for _, id := range []string{"refresh", "sidebar-refresh", "live-state", "sidebar-live-state", "page-age", "sidebar-page-age", "appearance"} {
		if strings.Contains(out.String(), `id="`+id+`"`) {
			t.Errorf("old live control %s remains", id)
		}
	}
}

func TestConfiguredDisplayTitleDoesNotChangeProjectIdentity(t *testing.T) {
	m := Model{Project: "demo", Dir: "/work/demo", Config: Config{DisplayTitle: "Team board"}}
	page := buildPage(m, "")
	if page.Project != "Team board" || page.Model.Dir != "demo" || m.Project != "demo" {
		t.Fatalf("display title changed project identity: page=%q model=%q source=%q", page.Project, page.Model.Dir, m.Project)
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<title>Team board · AMQ board</title>`, `<strong>AMQ board</strong><span>Team board</span>`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("configured display page lacks %q", want)
		}
	}
}

func staleNoticePrecedesApp(t *testing.T) {
	var out strings.Builder
	if err := WriteHTML(&out, Model{Stale: true}, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	stale := strings.Index(html, `<p class="snapshot-stale`)
	app := strings.Index(html, `<div class="app"`)
	if stale < 0 || app < 0 || stale > app {
		t.Error("the stale notice must precede the application shell")
	}
}

func navigationIconTemplatesCoverEveryHTMLRoute(t *testing.T) {
	for _, v := range boardViews {
		if v.nav == cliOnly {
			continue
		}
		var out strings.Builder
		if err := pageTemplate().ExecuteTemplate(&out, "nav-icon", v.routeID()); err != nil || !strings.Contains(out.String(), "<svg") {
			t.Errorf("registered HTML route %s has no icon: %v", v.routeID(), err)
		}
	}
}

func withoutEmbeddedAssets(page string) string {
	page = regexp.MustCompile(`(?s)<script\b[^>]*>.*?</script>`).ReplaceAllString(page, "")
	return regexp.MustCompile(`(?s)<style\b[^>]*>.*?</style>`).ReplaceAllString(page, "")
}

func assertNoDanglingFragments(t *testing.T, page string) {
	t.Helper()
	page = withoutEmbeddedAssets(page)
	ids := map[string]bool{}
	firstView := strings.Index(page, `<section class="view`)
	for _, match := range regexp.MustCompile(`\bid="([^"]+)"`).FindAllStringSubmatchIndex(page, -1) {
		if firstView < 0 || match[0] < firstView {
			continue
		}
		ids[stdhtml.UnescapeString(page[match[2]:match[3]])] = true
	}
	for _, match := range regexp.MustCompile(`\bhref="#([^"]+)"`).FindAllStringSubmatch(page, -1) {
		fragment := stdhtml.UnescapeString(match[1])
		if fragment == "content" {
			continue
		}
		if !ids[fragment] {
			t.Errorf("fragment #%s has no target", fragment)
		}
	}
}
