package board

import (
	"encoding/json"
	"strings"
	"testing"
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
	for _, name := range []string{"example", "inbox", "home", "flow", "floor", "cost", "requests", "orders", "history", "sources", "next"} {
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
	if !strings.Contains(html, `data-view="decisions"`) {
		t.Fatal("Decisions missing from main sections")
	}
}

func TestConfiguredPageSetControlsEveryFace(t *testing.T) {
	m := Model{Config: Config{
		Pages:       []string{"home", "decisions", "inbox", "requests", "orders"},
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
	at := -1
	for _, id := range []string{"home", "decisions", "inbox", "requests", "orders"} {
		next := strings.Index(nav, `data-view-link="`+id+`"`)
		if next <= at {
			t.Fatalf("%s missing or out of flat list order in navigation", id)
		}
		at = next
	}
	for _, id := range []string{"flow", "floor", "cost", "history", "sources", "next"} {
		if strings.Contains(html, `data-view="`+id+`"`) || strings.Contains(html, `data-view-link="`+id+`"`) || strings.Contains(html, `href="#view-`+id+`"`) {
			t.Errorf("hidden %s remains rendered or linked", id)
		}
		if _, err := SelectView(id, Snapshot{}, &m, true); err == nil {
			t.Errorf("hidden %s selects for text or JSON", id)
		}
	}
	if got := strings.Join(ViewNamesFor(m.Config), ","); got != "home,decisions,inbox,requests,orders" {
		t.Errorf("ViewNames = %s", got)
	}
	spec, err := SelectView("home", Snapshot{}, &m, true)
	if err != nil || spec.JSONFields(m)["view"] != "home" {
		t.Fatalf("selected JSON does not use configured registry: %+v, %v", spec.JSONFields(m), err)
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "home"); err != nil || text.Len() == 0 {
		t.Fatalf("configured text view: %v", err)
	}
	if err := WriteViewText(&text, m, "flow"); err == nil {
		t.Fatal("hidden text view was accepted")
	}
}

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
