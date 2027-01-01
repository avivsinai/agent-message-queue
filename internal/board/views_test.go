package board

import (
	"encoding/json"
	stdhtml "html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// loadedPageConfig reads a page selection through LoadConfig, so a test
// renders only page sets a user file can produce.
func loadedPageConfig(t *testing.T, body string) Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "board.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := LoadConfig(path, "")
	if len(warnings) != 0 {
		t.Fatalf("page selection %s warned: %v", body, warnings)
	}
	return cfg.Board
}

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

// The CLI prints the registry order in its help and in the unknown-view
// error, so the registry keeps the release order. The menu has its own order.
func TestViewNamesKeepTheReleaseOrder(t *testing.T) {
	release := []string{"newteam", "inbox", "home", "decisions", "flow", "coders", "floor", "team",
		"cost", "status", "models", "requests", "orders", "instructions", "history", "sources", "next"}
	if got := ViewNames(); strings.Join(got, ", ") != strings.Join(release, ", ") {
		t.Fatalf("view names = %v\nwant the release order %v", got, release)
	}
	var menu []string
	for _, v := range boardViews {
		if v.nav == primaryNav {
			menu = append(menu, v.ID)
		}
	}
	if got, want := slices.Sorted(slices.Values(menu)), slices.Sorted(slices.Values(defaultPages)); !slices.Equal(got, want) {
		t.Fatalf("menu pages %s differ from the views with an HTML page %s", want, got)
	}
}

// With no page list the sidebar follows the menu order: Inbox, Work, Teams
// with the open teams under it, Rules, Usage, Health. Inbox is the landing page.
func TestDefaultSidebarFollowsTheMenuOrder(t *testing.T) {
	var out strings.Builder
	m := Model{Config: DefaultConfig()}
	m.TeamPage.Sessions = []TeamSessionPage{{Session: "alpha", ID: "team/alpha", Name: "alpha"}}
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	if !strings.Contains(html, `data-default-view="inbox"`) {
		t.Error("the landing page is not the Inbox")
	}
	sidebar := sourceBlock(t, html, `<nav id="sidebar"`, `</nav>`)
	if strings.Contains(sidebar, `data-view-link="home"`) || strings.Contains(html, `data-view="home"`) {
		t.Error("the board still has a Home page")
	}
	last := -1
	for _, entry := range []string{`href="#inbox"`, `href="#work"`, `href="#teams"`, `<a class="nav-item team-item" href="#team%2falpha" data-view-link="teams">alpha</a>`, `href="#rules"`, `href="#usage"`, `href="#health"`} {
		at := strings.Index(sidebar, entry)
		if at <= last {
			t.Fatalf("sidebar has %s out of order", entry)
		}
		last = at
	}
}

func TestConfiguredPageSetControlsHTMLAndKeepsMachineFaces(t *testing.T) {
	m := Model{Config: Config{Pages: []string{"team", "inbox", "orders"}, LandingView: "team"}}
	m.Inbox.Items = make([]OwnerItem, 2)
	m.Orders = make([]StandingOrder, 2)
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	markup := withoutEmbeddedAssets(html)
	for _, want := range []string{
		`data-default-view="teams"`, `<div class="brand"><span class="brand-name">AMQ Board</span>`,
		`aria-label="Inbox, 2 waiting"`, `data-view="teams"`, `data-view="inbox"`, `data-view="rules"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("configured page lacks %q", want)
		}
	}
	// The sidebar keeps the configured page order.
	teams, inbox, rules := strings.Index(markup, `data-view-link="teams"`), strings.Index(markup, `data-view-link="inbox"`), strings.Index(markup, `data-view-link="rules"`)
	if teams < 0 || inbox < teams || rules < inbox {
		t.Errorf("sidebar order is not the configured order: teams %d, inbox %d, rules %d", teams, inbox, rules)
	}
	for _, id := range []string{"home", "usage", "health"} {
		if strings.Contains(markup, `data-view="`+id+`"`) || strings.Contains(markup, `data-view-link="`+id+`"`) {
			t.Errorf("unlisted HTML route %s remains rendered", id)
		}
	}
	for _, id := range []string{"floor", "cost", "history", "sources", "next"} {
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

// Flow data with older shipped work links nowhere on the web board: History
// has no web page.
func TestPageSetOmitsFlowHistoryLinks(t *testing.T) {
	m := Model{Config: DefaultConfig()}
	m.Flow = []StageView{{ID: StageShipped, Title: "Shipped", Omitted: 2}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), `href="#view-history"`) {
		t.Error("the board links to the removed History page")
	}
	assertNoDanglingFragments(t, out.String())
}

// The Rules page points permission questions to the Inbox, so a page set
// without the Inbox shows no orphaned Inbox link.
func TestPageSetOmitsInboxAttentionArrow(t *testing.T) {
	render := func(pages ...string) string {
		m := Model{Config: Config{Pages: pages}, Inbox: Inbox{Items: []OwnerItem{{Title: "Pick a cache format"}}}}
		var out strings.Builder
		if err := WriteHTML(&out, m, ""); err != nil {
			t.Fatal(err)
		}
		return withoutEmbeddedAssets(out.String())
	}
	if html := render("orders", "inbox"); !strings.Contains(html, `are in your <a href="#inbox">Inbox</a>`) {
		t.Error("Rules does not point permission questions to the Inbox")
	}
	html := render("orders", "team")
	if strings.Contains(html, `href="#inbox"`) {
		t.Error("a page keeps an orphaned Inbox link without the Inbox page")
	}
	assertNoDanglingFragments(t, html)
}

// Health shows words in the menu only when something needs a look, and the
// Inbox count is the only number there: an agent that needs a look puts no
// number on Teams.
func TestHealthMenuWordsOnlyWithProblems(t *testing.T) {
	menu := func(m Model) string {
		t.Helper()
		var out strings.Builder
		if err := WriteHTML(&out, m, ""); err != nil {
			t.Fatal(err)
		}
		return sourceBlock(t, out.String(), `<nav id="sidebar"`, `</nav>`)
	}
	problems := menu(healthFixture(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)))
	if !strings.Contains(problems, `aria-label="Health, 2 need a look"`) || !strings.Contains(problems, `<span>Health</span></span><span class="nav-count">2 need a look</span></a>`) {
		t.Error("Health does not say how many problems need a look")
	}
	if !strings.Contains(problems, `<span>Teams</span></span></a>`) || strings.Count(problems, `class="nav-count"`) != 1 {
		t.Error("the menu has a number that is not the Inbox count")
	}
	if partial := menu(Model{Sources: []SourceView{{Name: "amq", Status: StatusOK, Partial: true}}}); !strings.Contains(partial, `<span class="nav-count">1 needs a look</span>`) {
		t.Error("Health does not mark a partly read source")
	}
	if quiet := menu(Model{}); strings.Contains(quiet, `class="nav-count"`) || strings.Contains(quiet, "a look") {
		t.Error("Health marks a problem without evidence")
	}
}

func TestPageSetHasNoDanglingFragmentLinks(t *testing.T) {
	m := Model{Config: loadedPageConfig(t, `{"pages":["orders","inbox"],"landing_view":"orders"}`)}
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
			name: "configured live header", model: Model{Config: loadedPageConfig(t, `{"pages":["team"],"landing_view":"team"}`)}, live: true,
			unique:  []string{"live", "live-text", "live-fail", "live-fail-text", "live-fail-age", "live-time", "sidebar", "page"},
			removed: []string{"refresh", "sidebar-refresh", "live-state", "sidebar-live-state", "page-age", "sidebar-page-age", "appearance", "menu-btn", "menu-count"},
		},
		{
			// The stale notice opens the page column; above the shell it pushed
			// the sidebar down.
			name: "stale notice opens the page column", model: Model{Stale: true},
			before: []string{`<div class="shell" id="app">`, `<div class="page" id="page">`, `<p class="snapshot-stale`, `</main>`},
		},
		// x36b.24 / daily page audit: the timer shows and hides the one
		// server-drawn stale notice instead of separately repairing the Floor.
		{
			name: "fresh stale switch template", model: healthFixture(now),
			want:        []string{`<html lang="en">`, `<p class="snapshot-stale is-stale" role="alert" hidden>`, `id="live-time"`, `<ul class="health-problems status-problems"`},
			checkAssets: true,
		},
		{
			name: "static stale switch template", model: stale,
			want:   []string{`<html lang="en">`, `<p class="snapshot-stale is-stale" role="alert"><span data-stale-text>This board is out of date: it was last updated 2 h ago.`, `Problems are not known. See the notice above.`},
			absent: []string{`<ul class="health-problems status-problems"`, `is-stale-snapshot`},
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
			for i := 1; i < len(test.before); i++ {
				first, second := strings.Index(html, test.before[i-1]), strings.Index(html, test.before[i])
				if first < 0 || second < 0 || first > second {
					t.Errorf("%q does not precede %q", test.before[i-1], test.before[i])
				}
			}
			if test.checkAssets {
				if strings.Contains(pageHTML, `<body class="{{if .Stale}}`) {
					t.Error("the root starts fresh; the publication clock owns later stale state")
				}
				if !strings.Contains(pageJS, `staleNode.hidden = !old;`) || strings.Contains(pageJS, `is-stale-snapshot`) {
					t.Error("the timer does not show and hide the one stale notice, or sets a stale class that styles nothing")
				}
				for _, forbidden := range []string{`floor.querySelectorAll(`, `querySelectorAll(".station.is-stale")`, `.textContent = "as of "`, `health.hidden = old`, `snapshot.classList.toggle(`} {
					if strings.Contains(pageJS, forbidden) {
						t.Errorf("the timer patches a seat element or secondary root: %q", forbidden)
					}
				}
				// The timer shows and hides the notice with its hidden attribute;
				// the notice's own flex display must not override it.
				if got := cssRuleDeclarations(pageCSS, "[hidden]")["display"]; got != "none!important" {
					t.Errorf("[hidden] sets display %q, want none !important, so a fresh page hides the stale notice", got)
				}
			}
		})
	}
}

func TestConfiguredDisplayTitleDoesNotChangeProjectIdentity(t *testing.T) {
	m := Model{Project: "demo", Dir: "/work/demo", Config: Config{DisplayTitle: "Team board"}}
	page := buildPage(m, "")
	if page.Model.Dir != "demo" || m.Project != "demo" {
		t.Fatalf("display title changed project identity: model=%q source=%q", page.Model.Dir, m.Project)
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	if !strings.Contains(html, `<title>Team board</title>`) {
		t.Error("configured display page does not use its configured title")
	}
	sidebar := sourceBlock(t, html, `<nav id="sidebar"`, `</nav>`)
	if got := strings.Count(sidebar, `<span class="brand-name">Team board</span>`); got != 1 {
		t.Errorf("sidebar configured title count = %d, want 1", got)
	}
	for _, unwanted := range []string{"AMQ Board", "demo", "brand-kit", "brand-project"} {
		if strings.Contains(sidebar, unwanted) {
			t.Errorf("sidebar retains project title content %q", unwanted)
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
