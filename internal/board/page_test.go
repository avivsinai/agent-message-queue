package board

import (
	"context"
	"encoding/json"
	"fmt"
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

	home := readHomePage(m)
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

func TestHomeJSONUsesEmptyArrays(t *testing.T) {
	data, err := json.Marshal(homeViewFields(Model{}))
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Home map[string]json.RawMessage `json:"home"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"needs", "decided", "flow", "floor"} {
		if got := string(envelope.Home[field]); got != "[]" {
			t.Errorf("empty home %s = %s, want []", field, got)
		}
	}
}

func TestHomeJSONUsesMachineRecordsAndTotals(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	m := Model{GeneratedAt: now}
	for i := 0; i < 6; i++ {
		m.Inbox.Items = append(m.Inbox.Items, OwnerItem{ID: fmt.Sprintf("q%d", i), Title: "Question", Kind: "question", Since: now})
		m.Inbox.Decided = append(m.Inbox.Decided, DecidedRecord{ID: fmt.Sprintf("d%d", i), Title: "Decision", Since: now})
	}
	m.Flow = []StageView{{ID: StageInProgress, Title: "In progress", CardIDs: []string{"a", "b"}, Omitted: 1}}
	m.Stations = []Station{{State: StationWorking}, {State: StationWorking}}
	data, err := json.Marshal(homeViewFields(m))
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Home struct {
			Needs        []OwnerItem     `json:"needs"`
			NeedsTotal   int             `json:"needs_total"`
			Decided      []DecidedRecord `json:"decided"`
			DecidedTotal int             `json:"decided_total"`
			Flow         []struct {
				ID    Stage  `json:"id"`
				Title string `json:"title"`
				Count int    `json:"count"`
			} `json:"flow"`
			Floor []struct {
				State StationState `json:"state"`
				Count int          `json:"count"`
			} `json:"floor"`
		} `json:"home"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	home := envelope.Home
	if len(home.Needs) != homeNeedsLimit || home.NeedsTotal != 6 || len(home.Decided) != homeDecidedLimit || home.DecidedTotal != 6 {
		t.Fatalf("home bounds/totals = %d/%d needs, %d/%d decided", len(home.Needs), home.NeedsTotal, len(home.Decided), home.DecidedTotal)
	}
	if home.Needs[0].ID != "q0" || !home.Needs[0].Since.Equal(now) || home.Decided[0].ID != "d0" || !home.Decided[0].Since.Equal(now) {
		t.Fatalf("home lost raw records: %s", data)
	}
	if len(home.Flow) != 1 || home.Flow[0].ID != StageInProgress || home.Flow[0].Count != 3 {
		t.Fatalf("home flow = %+v", home.Flow)
	}
	if len(home.Floor) != 1 || home.Floor[0].State != StationWorking || home.Floor[0].Count != 2 {
		t.Fatalf("home floor = %+v", home.Floor)
	}
	for _, presentation := range []string{"more in Inbox", "Decided without you", "target", "glyph"} {
		if strings.Contains(string(data), presentation) {
			t.Errorf("machine JSON contains %q: %s", presentation, data)
		}
	}
}

func TestHomeTextSeparatesDecisionsAndNamesEmptyGroups(t *testing.T) {
	m := Model{Inbox: Inbox{Decided: []DecidedRecord{{ID: "d", Title: "Use weekly review"}}}}
	var out strings.Builder
	writeHome(&out, m)
	if strings.Contains(out.String(), "(Decided without you") {
		t.Fatalf("decision repeats its section heading as an item kind:\n%s", out.String())
	}
	for _, want := range []string{"Needs you:\n  none\n", "Decided without you:\n  Use weekly review", "Work:\n  none\n", "Fleet:\n  none\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, out.String())
		}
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
	if !strings.Contains(html, `data-default-view="inbox"`) {
		t.Fatal("Home changed the Inbox landing view")
	}
	inboxAt := strings.Index(html, `id="view-inbox"`)
	homeAt := strings.Index(html, `id="view-home"`)
	flowAt := strings.Index(html, `id="view-flow"`)
	if inboxAt < 0 || homeAt <= inboxAt || flowAt <= homeAt {
		t.Fatalf("view order is not Inbox, Home, Flow: %d, %d, %d", inboxAt, homeAt, flowAt)
	}
	home := html[homeAt:flowAt]
	// The intro and Needs-you section use the same group spacing as the
	// later Home sections.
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
