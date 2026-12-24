package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// The selected history window belongs to the whole HTTP render. One reader's
// page, model, or pane cannot reuse another reader's response buffer or model.
func TestLiveHistoryWindowIsolatesConcurrentResponses(t *testing.T) {
	now := time.Date(2026, 12, 9, 20, 0, 0, 0, time.UTC)
	zero := 0.0
	home := "/fixture/local-account"
	t.Setenv("HOME", home)
	threadDirectory := "rollout-019f0000-0000-7000-8000-000000000001"
	buckets := []usage.HistoryBucket{
		{Time: now.Add(-time.Hour), Model: "public-model", Harness: "claude", Session: "private-native-window", Cwd: home, Counts: usage.Counts{In: 1000, Cost: &zero, CostKind: usage.ListPrice}, CostKind: usage.ListPrice},
		{Time: now.Add(-25 * time.Hour), Model: "public-model", Harness: "claude", Session: "private-native-window", Cwd: "/fixture/" + threadDirectory, Counts: usage.Counts{In: 6000, Cost: &zero, CostKind: usage.ListPrice}, CostKind: usage.ListPrice},
	}
	doc := usage.HistoryViewSnapshot{
		Schema: usage.HistoryViewSchema, SourceTime: now,
		Pass:  &edge.HistoryPass{State: "complete"},
		Merge: usage.HistoryMerge{Buckets: buckets, Stats: usage.HistoryMergeStats{Rows: len(buckets), Full: true}},
	}
	builds := 0
	live := &Live{
		Load: func() (FileConfig, []string) { return DefaultFileConfig(), nil },
		Build: func(context.Context, FileConfig) Model {
			builds++
			model := Model{labelKey: testLabelKey, Generation: 3, Config: DefaultFileConfig().Board, GeneratedAt: now, PublishedAt: now, Dir: "/work/project", Project: "project"}
			model.MachineHistoryData = &doc
			return model
		},
		Now:  func() time.Time { return now },
		Logf: func(string, ...any) {},
		Ctx:  context.Background(),
	}
	live.ReadRequests()
	handler := live.Handler("token", "host")
	get := func(window, endpoint string) ([]byte, error) {
		request := httptest.NewRequest(http.MethodGet, "http://host/token/"+endpoint, nil)
		if window != "" {
			request.URL.RawQuery = "history_window=" + window
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			return nil, fmt.Errorf("%s %q: HTTP %d", window, endpoint, response.Code)
		}
		body := response.Body.Bytes()
		for _, native := range []string{"private-native-window", "local-account", threadDirectory} {
			if strings.Contains(string(body), native) {
				return nil, fmt.Errorf("%s %q: native identifier %q escaped", window, endpoint, native)
			}
		}
		switch endpoint {
		case "":
			marker := `<p class="usage-tokens">1k tokens · `
			if window != "5h" {
				marker = `<p class="usage-tokens">7k tokens · `
			}
			if !strings.Contains(string(body), marker) {
				return nil, fmt.Errorf("%s page: missing %q", window, marker)
			}
		case "model.json":
			var model struct {
				History MachineHistory `json:"machine_history"`
			}
			if err := json.Unmarshal(body, &model); err != nil {
				return nil, fmt.Errorf("%s model: %w", window, err)
			}
			want := int64(7000)
			if window == "5h" {
				want = 1000
			}
			if model.History.TokenTotal == nil || model.History.TokenTotal.Total != want || model.History.Window != window {
				return nil, fmt.Errorf("%s model: window=%q total=%+v", window, model.History.Window, model.History.TokenTotal)
			}
		case "pane.json":
			var pane PaneModel
			if err := json.Unmarshal(body, &pane); err != nil {
				return nil, fmt.Errorf("%s pane: %w", window, err)
			}
		}
		return body, nil
	}

	windows := []string{"5h", "7d", "30d", "all"}
	endpoints := []string{"", "model.json", "pane.json"}
	var wg sync.WaitGroup
	errs := make(chan error, len(windows)*16*len(endpoints))
	for i := 0; i < 16; i++ {
		for _, window := range windows {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for _, endpoint := range endpoints {
					if _, err := get(window, endpoint); err != nil {
						errs <- err
					}
				}
			}()
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	// A pane request has no history query. It gets 7d without changing a
	// previously rendered 5h or all-time page's retained response bytes.
	now = now.Add(3 * time.Minute)
	if _, err := get("", "pane.json"); err != nil {
		t.Fatal(err)
	}
	for _, window := range windows {
		if _, err := get(window, ""); err != nil {
			t.Fatal(err)
		}
	}
	if builds == 0 {
		t.Fatal("no request refreshed its history window")
	}
	live.mu.Lock()
	variants := len(live.windowViews)
	live.mu.Unlock()
	if variants != len(windows) {
		t.Fatalf("retained %d window variants, want a bound of %d", variants, len(windows))
	}
}

func TestCostWindowMatchesHistorySelector(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	shortCost, weekCost := 1.25, 2.50
	short := Usage{Window: "5h", CostUSD: &shortCost}
	week := Usage{Window: "7d", CostUSD: &weekCost}
	usageView := &UsageView{
		Fleet:       []Usage{short, week},
		FleetByKind: []FleetKind{{Kind: usage.KindSubscription, Usage: []Usage{short, week}}},
		Accounts: []AccountUsage{{Key: "generic", Harness: "pi", Kind: usage.KindSubscription, Active: true,
			Limits:  []usage.Limit{{Kind: "credits", Balance: "50", Source: "fixture", AsOf: now}},
			Workers: []WorkerUsage{{Session: "alpha", Handle: "red-seat", Usage: []Usage{short, week}}}}},
		SeatTurns: []SeatTurns{{Session: "alpha", Handle: "red-seat", DoorbellTurns: 1}},
	}
	pageFor := func(window string) pageCost {
		model := WithMachineHistoryWindow(Model{labelKey: testLabelKey, Usage: usageView, GeneratedAt: now}, window)
		return costViewPage(&pageData{}, model).(pageCost)
	}
	shortPage := pageFor("5h")
	if shortPage.Window != "5 h" || len(shortPage.Seats) != 1 || len(shortPage.Turns) != 0 || len(shortPage.Limits) != 1 {
		t.Fatalf("5h board presentation = %+v", shortPage)
	}
	weekPage := pageFor("7d")
	if weekPage.Window != "7 d" || len(weekPage.Seats) != 1 || len(weekPage.Turns) != 1 || len(weekPage.Limits) != 1 {
		t.Fatalf("7d board presentation = %+v", weekPage)
	}
	for _, window := range []string{"30d", "all"} {
		page := pageFor(window)
		if page.WindowNotice == "" || len(page.Seats) != 0 || len(page.Models) != 0 || len(page.Limits) != 1 || page.Headline != "" {
			t.Fatalf("%s did not retain only applicable board facts: %+v", window, page)
		}
	}
	legacyPage := costViewPage(&pageData{}, Model{Usage: usageView, GeneratedAt: now}).(pageCost)
	if legacyPage.WindowNotice != "" || legacyPage.Window != "7 d" || len(legacyPage.Limits) != 1 || len(legacyPage.Kinds) != 1 || len(legacyPage.Kinds[0].Windows) != 2 {
		t.Fatalf("legacy board presentation changed: %+v", legacyPage)
	}
	historyEnabled := *usageView
	monthCost := 4.0
	month := Usage{Window: "30d", CostUSD: &monthCost}
	historyEnabled.Fleet = append(historyEnabled.Fleet, month)
	historyEnabled.FleetByKind = []FleetKind{{Kind: usage.KindSubscription, Usage: append([]Usage{}, short, week, month)}}
	documented := &usage.HistoryViewSnapshot{Schema: usage.HistoryViewSchema, SourceTime: now}
	defaultPage := costViewPage(&pageData{}, WithMachineHistorySnapshot(Model{labelKey: testLabelKey, Usage: &historyEnabled, GeneratedAt: now, UsageState: "ready"}, documented)).(pageCost)
	if defaultPage.Window != "7 d" || len(defaultPage.Seats) != 1 || !strings.Contains(defaultPage.Seats[0].Cost, "$2.50") || len(defaultPage.Turns) != 1 {
		t.Fatalf("history-enabled static page did not default to 7d: %+v", defaultPage)
	}
	costOnly := costViewPage(&pageData{}, Model{Usage: &historyEnabled, GeneratedAt: now}).(pageCost)
	if costOnly.Window != "30d" {
		t.Fatalf("cost-only presentation lost its original longest window: %+v", costOnly.Window)
	}
	if len(usageView.Fleet) != 2 || len(usageView.FleetByKind[0].Usage) != 2 || len(usageView.SeatTurns) != 1 {
		t.Fatal("window projection mutated the source usage facts")
	}
	fields := costViewFields(Model{Usage: usageView})
	projected, ok := fields["usage"].(*UsageView)
	if !ok || projected == usageView {
		t.Fatal("JSON returned the source object instead of the public projection")
	}
	if !reflect.DeepEqual(projected, publicUsageView(testLabelKey, usageView)) {
		t.Fatal("JSON lost or bypassed the public source facts")
	}
	if _, ok := costViewFields(Model{})["usage"]; ok {
		t.Fatal("JSON must omit absent source usage facts")
	}
}

func TestMachineHistoryWindowsSeparateRecentFromOlderTotals(t *testing.T) {
	model, view := machineHistoryFixtureModel(t)
	cost := 0.14
	view.Merge.Buckets = append(view.Merge.Buckets, usage.HistoryBucket{
		Time: view.SourceTime.Add(-20 * time.Hour), Model: "claude-sonnet-4-6", Cwd: "/work/red", Session: "native-red", Harness: "claude",
		Prompt: 25_000, Counts: usage.Counts{In: 4_000, Out: 800, CacheRead: 20_000, CacheWrite: 1_200, CacheWrite1h: 400, Cost: &cost, CostKind: usage.ListPrice}, CostKind: usage.ListPrice,
	})
	view.Merge.Stats.Rows++
	view.Merge.Stats.Revision++
	model = WithMachineHistorySnapshot(model, &view)
	five := WithMachineHistoryWindow(model, "5h")
	if got := machineMoney(five.MachineHistory.CostUSD); got != "$0.86" {
		t.Fatalf("five-hour total = %s, want $0.86", got)
	}
	if five.MachineHistory.TokenTotal.Total != 128_830 || five.MachineHistory.TokenTotal.Fresh != 34_830 {
		t.Fatalf("five-hour tokens = %+v", five.MachineHistory.TokenTotal)
	}
	seven := WithMachineHistoryWindow(five, "7d")
	if got := machineMoney(seven.MachineHistory.CostUSD); got != "$1.00" {
		t.Fatalf("seven-day total = %s, want $1.00", got)
	}
	if seven.MachineHistory.TokenTotal.Total != 154_830 || seven.MachineHistory.TokenTotal.Fresh != 40_830 {
		t.Fatalf("seven-day tokens = %+v", seven.MachineHistory.TokenTotal)
	}
}

func TestMachineHistoryWindowHeaderLinks(t *testing.T) {
	model, _ := machineHistoryFixtureModel(t)
	var body bytes.Buffer
	if err := WriteHTML(&body, model, ""); err != nil {
		t.Fatal(err)
	}
	start := strings.Index(body.String(), `id="machine-history"`)
	if start < 0 {
		t.Fatal("history section was not rendered")
	}
	header := strings.LastIndex(body.String()[:start], `class="usage-head"`)
	end := strings.Index(body.String()[start:], `class="usage-project"`) + start
	if header < 0 || end <= start {
		t.Fatal("history does not follow its header and precede project usage")
	}
	section := body.String()[header:start]
	choices := []struct{ value, label string }{{"5h", "5 h"}, {"7d", "7 d"}, {"30d", "30 d"}, {"all", "All"}}
	previous := -1
	for _, choice := range choices {
		link := `href="?view=cost&amp;history_window=` + choice.value + `#usage" data-history-window="` + choice.value + `"`
		at := strings.Index(section, link)
		if at < 0 || at < previous {
			t.Errorf("missing or out-of-order %s navigation link", choice.value)
		}
		previous = at
		if !strings.Contains(section, ">"+choice.label+"</a>") {
			t.Errorf("missing %s link label %q", choice.value, choice.label)
		}
	}
	if got := strings.Count(section, `aria-current="page"`); got != 1 {
		t.Errorf("selected links = %d, want 1", got)
	}
	// The window choices are one chip row; the selected chip is the one marked on.
	if got := strings.Count(section, `<a class="chip on" href=`); got != 1 || !strings.Contains(section, `<nav class="chips" aria-label="History window">`) {
		t.Errorf("window choices are not one chip row with one selected chip: %d", got)
	}
	if strings.Contains(section, `<select`) || strings.Contains(section, `<noscript`) || strings.Contains(pageJS, "data-history-window") {
		t.Error("window navigation should use ordinary links without a select or history-specific JavaScript")
	}
	invalid := buildMachineHistoryPage(Model{MachineHistory: &MachineHistory{Enabled: true, Window: "not-a-window"}})
	selected := 0
	for _, choice := range invalid.Choices {
		if choice.Selected {
			selected++
			if choice.Value != "7d" {
				t.Errorf("invalid window selected %q, want 7d", choice.Value)
			}
		}
	}
	if selected != 1 {
		t.Errorf("invalid input has %d selected links, want one seven-day link", selected)
	}
}
