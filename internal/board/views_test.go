package board

import (
	"bytes"
	"encoding/json"
	stdhtml "html"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestRegisteredViewAppearsOnEveryFace(t *testing.T) {
	// A new first view supplies its projection and partial in one place.
	// The page, CLI text and selected JSON must all reach it.
	example := ViewSpec{
		ID: "example", Title: "Example", nav: primaryNav,
		page:   func(_ *pageData, m Model) any { return m.Project },
		text:   func(b *strings.Builder, m Model) { b.WriteString(m.Project) },
		fields: func(m Model) map[string]any { return map[string]any{"example": m.Project} },
	}
	tmpl, err := loadPageTemplate().Parse(`{{define "example.html"}}<section id="view-{{.ID}}" data-view="{{.ID}}">{{.Data}}</section>{{end}}`)
	if err != nil {
		t.Fatal(err)
	}
	views := append(viewRegistry{example}, boardViews...)
	if spec, err := views.lookup("decisions"); err != nil || spec.nav != secondaryNav {
		t.Fatalf("Decisions must be under More, got %+v, %v", spec, err)
	}
	m := Model{Project: "registry example"}
	var page strings.Builder
	if err := writePage(&page, m, buildPage(m, ""), views, tmpl); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	if !strings.Contains(html, `data-default-view="example"`) || !strings.Contains(html, `data-view="example">registry example</section>`) {
		t.Fatal("new landing view missing from page")
	}
	_, nav, ok := strings.Cut(html, `aria-label="Board views">`)
	if !ok {
		t.Fatal("missing navigation")
	}
	nav, sections, ok := strings.Cut(nav, "</nav>")
	if !ok {
		t.Fatal("missing navigation end")
	}
	for _, name := range []string{"example", "inbox", "home", "flow", "cost", "models", "requests", "orders", "history", "sources", "next"} {
		v, err := views.lookup(name)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if err := v.WriteText(&out, m); err != nil || out.Len() == 0 {
			t.Fatalf("%s text: %v", name, err)
		}
		fields := v.JSONFields(m)
		if _, err := json.Marshal(fields); err != nil || fields["view"] != name {
			t.Fatalf("%s JSON: %v", name, err)
		}
		if name == "example" && (fields["example"] != m.Project || !strings.HasSuffix(out.String(), m.Project)) {
			t.Fatal("example projection missing")
		}
		link, section := `data-view-link="`+name+`"`, `data-view="`+name+`"`
		if name == "next" {
			if strings.Contains(nav, link) || strings.Contains(sections, section) {
				t.Fatal("CLI-only Next appeared in HTML")
			}
			continue
		}
		_, nav, ok = strings.Cut(nav, link)
		if !ok {
			t.Fatalf("%s missing or out of order in navigation", name)
		}
		_, sections, ok = strings.Cut(sections, section)
		if !ok {
			t.Fatalf("%s missing or out of order in main sections", name)
		}
	}
	costNav := strings.Index(html, `data-view-link="cost"`)
	floorNav := strings.Index(html, `data-view-link="floor"`)
	secondaryNav := strings.Index(html, `<details class="secondary-nav`)
	if costNav < 0 || floorNav <= costNav || secondaryNav < 0 || floorNav < secondaryNav {
		t.Fatal("Floor must follow Cost under More in the navigation")
	}
	teamSpec, err := views.lookup("team")
	if err != nil || teamSpec.nav != primaryNav {
		t.Fatalf("Teams must stay in the primary navigation: %+v, %v", teamSpec, err)
	}
	_, content, ok := strings.Cut(html, `<main id="content">`)
	if !ok {
		t.Fatal("missing content root")
	}
	floorAt := strings.Index(content, `data-view="floor"`)
	teamAt := strings.Index(content, `data-view="team"`)
	costAt := strings.Index(content, `data-view="cost"`)
	if floorAt < 0 || teamAt <= floorAt || costAt <= teamAt {
		t.Fatal("Team content must follow Floor and precede Cost")
	}
	if !strings.Contains(html, `data-view-link="team" data-primary-team`) && !strings.Contains(html, `data-primary-team data-view-link="team"`) {
		t.Fatal("Teams missing from the main navigation")
	}
	var teamText strings.Builder
	if err := teamSpec.WriteText(&teamText, m); err != nil || teamText.Len() == 0 {
		t.Fatalf("Team text: %v", err)
	}
	if fields := teamSpec.JSONFields(m); fields["view"] != "team" {
		t.Fatalf("Team fields: %+v", fields)
	}
	if !strings.Contains(html, `data-view="decisions"`) {
		t.Fatal("Decisions missing from main sections")
	}
}

func TestConfiguredPageSetControlsHTMLAndKeepsMachineFaces(t *testing.T) {
	m := Model{Config: Config{
		Pages:       []string{"decisions", "home", "flow", "inbox", "requests", "orders"},
		LandingView: "home",
		NavLayout:   "sidebar",
	}}
	m.Inbox.Items = make([]OwnerItem, 2)
	m.Decisions.Total = 3
	m.Orders = make([]StandingOrder, 2)
	m.Requests.Recent = []Request{{Open: true}, {Open: false}}
	m.Requests.Older = []Request{{Open: true}}
	m.Requests.Undated = []Request{{Open: false}}

	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{
		`data-default-view="home" data-navigation="sidebar"`,
		`class="brand" href="#view-home"`,
		`aria-label="Inbox, 2 waiting"`,
		`aria-label="Decisions, 3"`,
		`aria-label="Requests, 2"`,
		`aria-label="Standing orders, 2"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("configured page lacks %q", want)
		}
	}
	_, nav, _ := strings.Cut(html, `aria-label="Board views">`)
	nav, _, _ = strings.Cut(nav, "</nav>")
	if got := strings.Count(nav, `class="nav-icon"`); got != len(m.Config.Pages) {
		t.Errorf("configured navigation has %d icons, want %d", got, len(m.Config.Pages))
	}
	if !strings.Contains(nav, `<summary>Settings</summary>`) || strings.Contains(nav, `<summary>More</summary>`) {
		t.Error("configured controls are not a collapsed Settings item")
	}
	if strings.Contains(nav, `settings-nav" open>`) {
		t.Error("Settings starts open")
	}
	if strings.Contains(nav, `class="sidebar-owner"`) {
		t.Error("Owner footer must stay outside the scrolling navigation")
	}
	if !strings.Contains(html, `</nav><div class="sidebar-owner">`) || !strings.Contains(html, `class="owner-name">Owner</span>`) {
		t.Error("configured sidebar lacks its static Owner footer")
	}
	at := -1
	for _, id := range []string{"decisions", "home", "flow", "inbox", "requests", "orders"} {
		next := strings.Index(nav, `data-view-link="`+id+`"`)
		if next <= at {
			t.Fatalf("%s missing or out of flat list order in navigation", id)
		}
		at = next
	}
	for _, id := range []string{"floor", "cost", "history", "sources", "projects", "next"} {
		if strings.Contains(html, `data-view="`+id+`"`) || strings.Contains(html, `data-view-link="`+id+`"`) || strings.Contains(html, `href="#view-`+id+`"`) {
			t.Errorf("unlisted %s remains rendered or linked", id)
		}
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

// Page-selection review: both the explanatory link and the older-shipped
// link disappear when History has no rendered section.
func TestPageSetOmitsFlowHistoryLinks(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"flow"}}}
	m.Flow = []StageView{{ID: StageShipped, Title: "Shipped", Omitted: 2}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), `href="#view-history"`) {
		t.Error("Flow links to unlisted History, including its older-shipped link")
	}
	assertNoDanglingFragments(t, out.String())
}

// Review of PR #2034: the decorative Inbox arrow has no meaning when its
// target page is not rendered.
func TestPageSetOmitsInboxAttentionArrow(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"flow"}}, Inbox: Inbox{Items: make([]OwnerItem, 1)}}
	var out bytes.Buffer
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "1 item waits on you") || strings.Contains(out.String(), `class="attention-go"`) {
		t.Error("Flow attention text must stay readable without an orphaned arrow")
	}
}

// Page-selection review: health remains readable without linking to a
// Floor section that the configured page set did not render.
func TestPageSetOmitsFloorHealthLink(t *testing.T) {
	m := healthFixture(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	m.Config.Pages = []string{"home"}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Fleet: 2 problems") {
		t.Fatal("fleet health text is missing")
	}
	if strings.Contains(out.String(), `href="#view-floor"`) {
		t.Error("fleet health links to unlisted Floor")
	}
	assertNoDanglingFragments(t, out.String())
}

// Page-selection review: an empty page configuration must preserve the
// existing default navigation counts.
func TestDefaultNavigationDoesNotGainPageSetCounts(t *testing.T) {
	m := Model{}
	m.Inbox.Items = make([]OwnerItem, 2)
	m.Decisions.Total = 3
	m.Orders = make([]StandingOrder, 2)
	m.Requests.Recent = []Request{{Open: true}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, id := range []string{"decisions", "requests", "orders"} {
		_, link, ok := strings.Cut(html, `data-view-link="`+id+`"`)
		if !ok {
			t.Fatalf("default navigation lacks %s", id)
		}
		link, _, _ = strings.Cut(link, "</a>")
		if strings.Contains(link, "nav-count") || strings.Contains(link, "aria-label") {
			t.Errorf("default %s gained a configured-page count: %s", id, link)
		}
	}
	if !strings.Contains(html, `aria-label="Inbox, 2 waiting"`) {
		t.Error("existing Inbox count changed")
	}
}

// Page-selection review: every fragment link must resolve when a target
// view or one of its Inbox records is outside the configured page set.
func TestPageSetHasNoDanglingFragmentLinks(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"home", "decisions"}, LandingView: "home"}}
	m.Inbox.Items = []OwnerItem{{ID: "q1", Title: "Question"}}
	m.Inbox.Decided = []DecidedRecord{{ID: "d1", Title: "Decided"}}
	m.Decisions = DecisionView{Total: 1, Records: []DecisionRecord{{DecidedRecord: DecidedRecord{Title: "Decision"}, InboxAnchor: "inbox-d1"}}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	assertNoDanglingFragments(t, out.String())
}

func TestConfiguredSidebarMirrorsLiveControls(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"home"}, LandingView: "home", NavLayout: "sidebar"}}
	var out strings.Builder
	if err := WriteLiveHTML(&out, m); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"refresh", "sidebar-refresh", "live-state", "sidebar-live-state", "page-age", "sidebar-page-age"} {
		if got := strings.Count(out.String(), `id="`+id+`"`); got != 1 {
			t.Errorf("live control %s appears %d times", id, got)
		}
	}
}

func TestConfiguredDisplayTitleDoesNotChangeProjectIdentity(t *testing.T) {
	m := Model{Project: "hq", Dir: "/work/hq", Config: Config{DisplayTitle: "AMQ Headquarters", Appearance: "light"}}
	page := buildPage(m, "")
	if page.Project != "AMQ Headquarters" || page.Model.Dir != "hq" || m.Project != "hq" {
		t.Fatalf("display title changed project identity: page=%q model=%q source=%q", page.Project, page.Model.Dir, m.Project)
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{`<title>AMQ Headquarters · AMQ</title>`, `<span class="project">AMQ Headquarters</span>`, `data-appearance="light"`} {
		if !strings.Contains(html, want) {
			t.Errorf("configured display page lacks %q", want)
		}
	}
}

func TestHomeOmitsHiddenFloorText(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"home"}}, Stale: true}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Last-known seat evidence is on Floor") {
		t.Error("Home names Floor outside the configured page set")
	}
	html := out.String()
	stale := strings.Index(html, `<p class="snapshot-stale`)
	for _, marker := range []string{`<header class="mast-band">`, `<div class="shell">`} {
		if at := strings.Index(html, marker); stale < 0 || at < 0 || stale > at {
			t.Errorf("configured stale banner must precede %s", marker)
		}
	}
}

// Regression: a configured Home hid Fleet data when no Floor page was available.
func TestHomeKeepsFleetFactsWithoutFloor(t *testing.T) {
	m := healthFixture(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	m.Config.Pages = []string{"home"}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	_, fleet, _ := strings.Cut(out.String(), `id="home-floor"`)
	fleet, _, _ = strings.Cut(fleet, "</section>")
	if !strings.Contains(fleet, "1 stalled") || strings.Contains(fleet, `class="item-meta current-only"`) {
		t.Errorf("Home hid its recorded Fleet facts with Floor unavailable: %s", fleet)
	}
}

func TestNavigationIconTemplatesCoverEveryConfiguredView(t *testing.T) {
	for _, v := range boardViews {
		if v.nav == cliOnly {
			continue
		}
		var out strings.Builder
		if err := pageTemplate().ExecuteTemplate(&out, "nav-icon", v.ID); err != nil || !strings.Contains(out.String(), "<svg") {
			t.Errorf("registered HTML view %s has no icon: %v", v.ID, err)
		}
	}
	for _, id := range []string{"org", "status", "roadmap", "projects", "usage", "coders"} {
		var out strings.Builder
		if err := pageTemplate().ExecuteTemplate(&out, "nav-icon", id); err != nil || !strings.Contains(out.String(), "<svg") {
			t.Errorf("upcoming view %s has no icon: %v", id, err)
		}
	}
}

func TestNamedNavigationHooksRenderOnlyWithProviderViews(t *testing.T) {
	views := viewRegistry{
		{ID: "new-team", Title: "New team", nav: primaryNav, navHook: "new-team", page: func(*pageData, Model) any { return nil }},
		{ID: "teams", Title: "Teams", nav: primaryNav, navHook: "teams", page: func(*pageData, Model) any { return nil }},
	}
	tmpl, err := loadPageTemplate().Parse(`{{define "new-team.html"}}<section data-view="new-team"></section>{{end}}{{define "teams.html"}}<section data-view="teams"></section>{{end}}{{define "nav-new-team"}}<div data-nav-hook="new-team">New team</div>{{end}}{{define "nav-teams"}}<div data-nav-hook="teams">Teams</div>{{end}}`)
	if err != nil {
		t.Fatal(err)
	}
	m := Model{}
	var out strings.Builder
	if err := writePage(&out, m, buildPage(m, ""), views, tmpl); err != nil {
		t.Fatal(err)
	}
	for _, hook := range []string{`data-nav-hook="new-team"`, `data-nav-hook="teams"`} {
		if !strings.Contains(out.String(), hook) {
			t.Errorf("provider does not populate %s", hook)
		}
	}
	out.Reset()
	if err := WriteHTML(&out, Model{}, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "data-nav-hook") {
		t.Fatal("navigation hooks render without provider views")
	}
}

func assertNoDanglingFragments(t *testing.T, page string) {
	t.Helper()
	ids := map[string]bool{}
	for _, match := range regexp.MustCompile(`\bid="([^"]+)"`).FindAllStringSubmatch(page, -1) {
		ids[stdhtml.UnescapeString(match[1])] = true
	}
	for _, match := range regexp.MustCompile(`\bhref="#([^"]+)"`).FindAllStringSubmatch(page, -1) {
		id := stdhtml.UnescapeString(match[1])
		if !ids[id] {
			t.Errorf("link targets missing fragment #%s", id)
		}
	}
}
