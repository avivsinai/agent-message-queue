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
	teamSpec, err := views.lookup("team")
	if err != nil || teamSpec.nav != secondaryNav {
		t.Fatalf("Team must be under More: %+v, %v", teamSpec, err)
	}
	floorAt := strings.Index(html, `data-view="floor"`)
	teamAt := strings.Index(html, `data-view="team"`)
	costAt := strings.Index(html, `data-view="cost"`)
	if floorAt < 0 || teamAt <= floorAt || costAt <= teamAt {
		t.Fatal("Team content must follow Floor and precede Cost")
	}
	if !strings.Contains(html, `data-view-link="team"`) {
		t.Fatal("Team missing from the More navigation")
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
