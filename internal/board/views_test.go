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

func TestHealthNavigationDotOnlyWithProblems(t *testing.T) {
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

func TestPageShellLiveAndStaleStates(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	stale := healthFixture(now)
	stale.PublishedAt, stale.Stale = stale.PublishedAt.Add(-2*time.Hour), true
	for _, test := range []struct {
		name            string
		model           Model
		live            bool
		want, absent    []string
		unique, removed []string
		before          []string
		checkAssets     bool
	}{
		{
			name: "configured live header", model: Model{Config: Config{Pages: []string{"flow"}, LandingView: "flow"}}, live: true,
			unique:  []string{"live", "live-text", "live-fail", "live-fail-text", "live-fail-age", "live-time", "menu-btn"},
			removed: []string{"refresh", "sidebar-refresh", "live-state", "sidebar-live-state", "page-age", "sidebar-page-age", "appearance"},
		},
		{
			name: "stale notice precedes app", model: Model{Stale: true},
			before: []string{`<p class="snapshot-stale`, `<div class="app"`},
		},
		// x36b.24 / daily page audit: the timer selects the one server-drawn stale
		// view through the root class instead of separately repairing the Floor.
		{
			name: "fresh stale switch template", model: healthFixture(now),
			want:        []string{`<html lang="en">`, `<p class="snapshot-stale is-stale" role="alert" hidden>`, `id="live-time"`, `<ul class="floor-problems status-problems"`},
			checkAssets: true,
		},
		{
			name: "static stale switch template", model: stale,
			want:   []string{`<html lang="en" class="is-stale-snapshot">`, `<p class="snapshot-stale is-stale" role="alert">STALE: published 2 h ago`, `Problems are not known. See the staleness notice above.`},
			absent: []string{`<ul class="floor-problems status-problems"`},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out strings.Builder
			var err error
			if test.live {
				err = WriteLiveHTML(&out, test.model)
			} else {
				err = WriteHTML(&out, test.model, "")
			}
			if err != nil {
				t.Fatal(err)
			}
			html := out.String()
			for _, want := range test.want {
				if !strings.Contains(html, want) {
					t.Errorf("HTML lacks %q", want)
				}
			}
			for _, absent := range test.absent {
				if strings.Contains(html, absent) {
					t.Errorf("HTML contains %q", absent)
				}
			}
			for _, id := range test.unique {
				if got := strings.Count(html, `id="`+id+`"`); got != 1 {
					t.Errorf("control %s appears %d times", id, got)
				}
			}
			for _, id := range test.removed {
				if strings.Contains(html, `id="`+id+`"`) {
					t.Errorf("old control %s remains", id)
				}
			}
			if len(test.before) == 2 {
				first, second := strings.Index(html, test.before[0]), strings.Index(html, test.before[1])
				if first < 0 || second < 0 || first > second {
					t.Errorf("%q does not precede %q", test.before[0], test.before[1])
				}
			}
			if test.checkAssets {
				if strings.Contains(pageHTML, `<body class="{{if .Stale}}`) {
					t.Error("the root starts fresh; the publication clock owns later stale state")
				}
				if !strings.Contains(pageJS, `document.documentElement.classList.toggle("is-stale-snapshot", old)`) {
					t.Error("the only stale toggle is not on documentElement")
				}
				for _, forbidden := range []string{`floor.querySelectorAll(`, `querySelectorAll(".station.is-stale")`, `.textContent = "as of "`, `health.hidden = old`, `snapshot.classList.toggle(`} {
					if strings.Contains(pageJS, forbidden) {
						t.Errorf("the timer patches a seat element or secondary root: %q", forbidden)
					}
				}
				if !strings.Contains(pageCSS, `.is-stale-snapshot .station {`) || !strings.Contains(pageCSS, `.is-stale-snapshot .current-facts {`) {
					t.Error("the root does not select last-known seat tone and current facts together")
				}
			}
		})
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
