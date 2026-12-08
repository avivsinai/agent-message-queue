package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHomePageBoundsRowsAndUsesExistingViewFacts(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, Config: DefaultConfig()}
	for i := 0; i < 6; i++ {
		m.Inbox.Items = append(m.Inbox.Items, OwnerItem{ID: fmt.Sprintf("q%d", i), Title: fmt.Sprintf("Question %d", i), Kind: "question", Since: now})
	}
	for i := 0; i < 3; i++ {
		m.Inbox.Decided = append(m.Inbox.Decided, DecidedRecord{ID: fmt.Sprintf("d%d", i), Title: fmt.Sprintf("Decision %d", i), Decided: "Two"})
	}
	m.Flow = []StageView{{ID: StageInProgress, Title: "In progress", CardIDs: []string{"a", "b"}, Omitted: 1}}
	m.Stations = []Station{{Session: "s1", Handle: "alpha", State: StationWorking}}

	projected, err := readHomePage(m)
	if err != nil {
		t.Fatal(err)
	}
	home := projected.(homePage)
	if len(home.Needs) != homeNeedsLimit || home.NeedsMore != "2 more in Inbox" {
		t.Fatalf("Needs rows = %d, more = %q", len(home.Needs), home.NeedsMore)
	}
	if len(home.Decided) != homeDecidedLimit || home.DecidedMore != "1 more in Inbox" {
		t.Fatalf("Decided rows = %d, more = %q", len(home.Decided), home.DecidedMore)
	}
	if home.Needs[0].Target != inboxAnchor("q0") || home.Decided[0].Target != inboxAnchor("decided/d0") {
		t.Fatal("Home does not link to the existing Inbox anchors")
	}
	if len(home.Flow) != 1 || home.Flow[0].Count != 3 {
		t.Fatalf("Flow counts = %+v", home.Flow)
	}
	if len(home.Floor) != 1 || !strings.Contains(home.Floor[0].Text, "1 working") {
		t.Fatalf("Floor counts = %+v", home.Floor)
	}
}

func TestHTMLRendersRegisteredHomeAndKeepsInboxFirst(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now, Config: DefaultConfig(), Inbox: Inbox{
		Items:   []OwnerItem{{ID: "hostile", Title: `<img src=x onerror="bad">`, Kind: "question", Since: now}},
		Decided: []DecidedRecord{{ID: "d", Title: "A decision", Decided: "First"}},
	}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	inboxAt := strings.Index(html, `id="view-inbox"`)
	homeAt := strings.Index(html, `id="view-home"`)
	flowAt := strings.Index(html, `id="view-flow"`)
	if inboxAt < 0 || homeAt <= inboxAt || flowAt <= homeAt {
		t.Fatalf("view order is not Inbox, Home, Flow: %d, %d, %d", inboxAt, homeAt, flowAt)
	}
	home := html[homeAt:flowAt]
	// P5 review: the intro and Needs-you section use the same group spacing
	// as the later Home sections.
	if !strings.Contains(home, `<p class="view-description request-group">`) {
		t.Error("Home intro does not give Needs you the standard section spacing")
	}
	if strings.Contains(home, `<img src=x`) || !strings.Contains(home, `&lt;img src=x`) {
		t.Fatal("Home did not escape projected text")
	}
	for _, want := range []string{"Needs you", "Decided without you", "Open Flow", "Open Floor"} {
		if !strings.Contains(home, want) {
			t.Errorf("Home lacks %q", want)
		}
	}
}

func TestRegisteredPageReadErrorStaysLocal(t *testing.T) {
	for _, tc := range []struct {
		name string
		read PageReader
		want string
	}{
		{name: "reader", want: "projection failed", read: func(Model) (any, error) { return nil, errors.New("projection failed") }},
		{name: "template", read: func(Model) (any, error) { return "wrong shape", nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			definition := PageDefinition{ID: "home", Title: "Home", Read: tc.read}
			page := renderRegisteredPage(pageTemplate, definition, Model{})
			if page.Error == "" || tc.want != "" && page.Error != tc.want {
				t.Fatalf("renderRegisteredPage error = %q, want %q", page.Error, tc.want)
			}
			var out strings.Builder
			if err := pageTemplate.Execute(&out, pageData{Live: true, Pages: []registeredPageView{page}}); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"Home could not be read.", "Try Update to read the latest snapshot."} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("page error lacks %q", want)
				}
			}
		})
	}
}

func TestRegisteredPageRejectsTemplateShapeErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		act  func()
	}{
		{name: "missing partial", act: func() {
			registerPage(PageDefinition{ID: "missing", Title: "Missing", Read: readHomePage})
		}},
		{name: "define", act: func() {
			parsePagePartial(template.New("define-test"), "define.html", []byte(`{{define "page-inbox"}}replacement{{end}}`))
		}},
		{name: "block", act: func() {
			parsePagePartial(template.New("block-test"), "block.html", []byte(`{{ block "page-inbox" . }}replacement{{end}}`))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("invalid registered partial did not panic")
				}
			}()
			tc.act()
		})
	}
}

func TestLiveUpdateReloadsRegisteredPage(t *testing.T) {
	const token, host = "0123456789abcdef0123456789abcdef", "127.0.0.1:4100"
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	model := Model{Generation: 1, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{{ID: "q", Title: "First reading", Kind: "question", Since: now}}}}
	live := &Live{
		Load:  func() (FileConfig, []string) { return DefaultFileConfig(), nil },
		Build: func(context.Context, FileConfig, bool) Model { return model },
		Now:   func() time.Time { return now }, Logf: func(string, ...any) {}, Ctx: context.Background(),
	}
	live.ReadyBytes = func(_ context.Context, _ Config, generation uint64, _ int64) bool {
		return generation == model.Generation
	}
	live.ReadRequests()
	live.Refresh(context.Background(), false)
	handler := live.Handler(token, host)
	get := func(path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://"+host+"/"+token+"/"+path, nil))
		return recorder
	}
	if initial := get(""); !strings.Contains(initial.Body.String(), "First reading") {
		t.Fatal("initial registered page lacks the first snapshot")
	}

	model = Model{Generation: 2, GeneratedAt: now.Add(time.Minute), PublishedAt: now.Add(time.Minute), Config: DefaultConfig(), Inbox: Inbox{Items: []OwnerItem{{ID: "q", Title: "Second reading", Kind: "question", Since: now}}}}
	// The existing 15-second script poll reads pane.json. Update then reloads
	// the page URL; both registered and original sections use these same bytes.
	pane := get("pane.json")
	var identity struct{ Generation uint64 }
	if err := json.Unmarshal(pane.Body.Bytes(), &identity); err != nil || identity.Generation != 2 {
		t.Fatalf("pane generation = %d, %v", identity.Generation, err)
	}
	updated := get("").Body.String()
	if !strings.Contains(updated, "Second reading") || strings.Contains(updated, "First reading") {
		t.Fatal("Update did not replace the registered page with the new snapshot")
	}
}
