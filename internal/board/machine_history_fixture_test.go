package board

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func machineHistoryFixturePass(t *testing.T) *edge.HistoryPass {
	t.Helper()
	data, err := os.ReadFile("testdata/usage-history-journal.json")
	if err != nil {
		t.Fatal(err)
	}
	var journal struct {
		History *edge.HistoryPass `json:"history"`
	}
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatal(err)
	}
	return journal.History
}

func machineHistoryFixture(t *testing.T) usage.HistoryViewSnapshot {
	t.Helper()
	data, err := os.ReadFile("testdata/usage-history-complete.json")
	if err != nil {
		t.Fatal(err)
	}
	view, err := usage.DecodeHistoryView(data)
	if err != nil {
		t.Fatal(err)
	}
	view.Pass = machineHistoryFixturePass(t)
	return view
}

func machineHistoryFixtureModel(t *testing.T) (Model, usage.HistoryViewSnapshot) {
	t.Helper()
	view := machineHistoryFixture(t)
	m := Model{labelKey: testLabelKey, GeneratedAt: view.SourceTime, UsageState: "ready", Conversations: []Conversation{
		{Session: "alpha", Handle: "red-seat", Provider: "claude", ID: "native-red", State: "ready"},
		{Session: "lab", Handle: "blue-seat", Provider: "pi", ID: "native-blue", State: "revoked"},
	}, Roster: []RosterSession{
		{Session: "alpha", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "alpha", Handle: "red-seat", Role: "code_reviewer", Harness: "claude"}}}},
		{Session: "lab", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "lab", Handle: "blue-seat", Role: "coder", Harness: "pi"}}}},
	}}
	return WithMachineHistorySnapshot(m, &view), view
}

func TestMachineHistoryFixtureFeedsAllFaces(t *testing.T) {
	model, view := machineHistoryFixtureModel(t)
	history := machineHistoryFields(model)
	if history.State != "last complete" || history.PricingBasis != "list_price_equivalent" || history.TokenTotal == nil || history.TokenTotal.Total != 128830 || history.TokenTotal.Fresh != 34830 {
		t.Fatalf("fixture total = %+v", history)
	}
	if history.CostUSD == nil || math.Abs(*history.CostUSD-0.86) > 1e-9 || history.UnpricedTokens == nil || *history.UnpricedTokens != 20800 || len(history.Models) != 4 || len(history.Seats) != 2 || len(history.Other) != 1 || len(history.Projects) != 3 {
		t.Fatalf("fixture groups = %+v", history)
	}
	encoded, err := json.Marshal(costViewFields(model))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	writeUsage(&text, model)
	var page bytes.Buffer
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"/work/red", "/work/blue", "/work/orange", "native-red", "native-blue", "native-unmapped"} {
		for name, body := range map[string]string{"html": page.String(), "text": text.String(), "json": string(encoded)} {
			if strings.Contains(body, secret) {
				t.Errorf("%s exposes %q", name, secret)
			}
		}
	}
	out := page.String()
	section := out[strings.Index(out, `id="machine-history"`):strings.Index(out, `id="usage-models"`)]
	for name, body := range map[string]string{"html": section, "text": text.String()} {
		if strings.Contains(strings.ToLower(body), "not recorded") {
			t.Errorf("%s contains a missing-value placeholder", name)
		}
	}
	if got := strings.Count(section, " input · "); got != 1 {
		t.Fatalf("History status token-component line count = %d, want 1", got)
	}
	for _, want := range []string{"All usage on this machine", "129k tokens", "35k fresh tokens", "$0.86", "list-price equivalent, 21k tokens with no price", "History status", "Last read: 48 files found, 2 read, 46 reused.", "Teams and sessions", "Seat</th>", "Role</th>", "Program</th>", "Subagent cost</th>", "This project, not a team seat", "Other on this machine", "By model", "By project", "unknown-remote-model", "red-seat", "code reviewer", "blue-seat"} {
		if !strings.Contains(section, want) {
			t.Errorf("fixture HTML lacks %q", want)
		}
	}
	// Owner rule: no byte counts and no ISO stamps on a page.
	if strings.Contains(section, "bytes") || strings.Contains(section, "T14:30:00Z") {
		t.Error("the Usage page shows a byte count or an ISO time")
	}
	if at, want := strings.Index(section, "$0.86"), strings.Index(section, "129k tokens"); at < 0 || want < 0 || at > want {
		t.Errorf("the list-price total must lead the token detail: dollars=%d tokens=%d", at, want)
	}
	machinePage := buildMachineHistoryPage(model)
	partialSeatCost := false
	for _, team := range machinePage.Teams {
		for _, seat := range team.Seats {
			if team.Name == "lab" && seat.Handle == "blue-seat" && seat.Role == "coder" && seat.Program == "pi" && seat.Cost.Amount == "$0.00" && seat.Cost.NoPrice == "21k tokens with no price" && seat.Subagent.Amount == "$0.00" {
				partialSeatCost = true
			}
		}
	}
	if !partialSeatCost {
		t.Errorf("partially priced seat hides its unknown-price tokens: %+v", machinePage.Teams)
	}
	if machinePage.ProjectCost.Amount != "$0.00" || model.MachineHistory.ProjectNotOnTeam.CostUSD != nil {
		t.Fatalf("empty non-team project's display and JSON zero states differ: page=%+v model=%+v", machinePage.ProjectCost, model.MachineHistory.ProjectNotOnTeam)
	}
	model.Stations = []Station{{Session: "alpha", Handle: "red-seat", State: StationWorking}}
	if teams := buildMachineHistoryPage(model).Teams; teams[0].Meta != string(StationWorking) || teams[0].SeatCount != "1 seat" {
		t.Fatalf("team summary did not carry floor state and seat count: %+v", teams[0])
	}
	teamOrder := strings.Index(section, "Teams and sessions")
	otherOrder := strings.Index(section, "Other on this machine")
	modelOrder := strings.Index(section, ">By model</h2>")
	if teamOrder < 0 || otherOrder <= teamOrder || modelOrder <= otherOrder {
		t.Fatalf("reference section order is wrong: teams=%d other=%d models=%d", teamOrder, otherOrder, modelOrder)
	}
	if !strings.Contains(text.String(), "subagent $0.50 of this seat (included)") {
		t.Fatal("text face does not identify the included subagent share")
	}
	fields := costViewFields(model)
	if _, ok := fields["machine_history"]; !ok {
		t.Fatal("fixture fields omit machine history")
	}
	if got := len(view.Merge.Buckets); got != 5 {
		t.Fatalf("fixture must retain its real bucket shape: %d", got)
	}
}

func TestMachineHistoryStateFaces(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		m := WithMachineHistoryStatus(Model{labelKey: testLabelKey, UsageState: UsageOff}, false, false)
		if h := machineHistoryFields(m); h.Enabled || h.State != "disabled" || h.CostUSD != nil || len(h.Models) != 0 {
			t.Fatalf("disabled history = %+v", h)
		}
	})
	t.Run("reading", func(t *testing.T) {
		m := WithMachineHistoryStatus(Model{labelKey: testLabelKey, UsageState: "ready"}, true, false)
		page := buildMachineHistoryPage(m)
		// A history still being read says so in one sentence, with no stand-in for the total.
		if page.ShowTotals || page.Total != "" || page.TotalText != "Reading the usage history. The machine total shows when the first read ends." {
			t.Fatalf("reading page = %+v", page)
		}
	})
	t.Run("partial", func(t *testing.T) {
		view := machineHistoryFixture(t)
		view.Pass.State, view.Pass.More = "partial", true
		view.Pass.ErrorCodes = []string{"cache_write"}
		view.Merge.Stats.More = true
		m := WithMachineHistorySnapshot(Model{labelKey: testLabelKey, UsageState: "ready"}, &view)
		if h := machineHistoryFields(m); h.State != "partial" || h.Pass.State != "partial" {
			t.Fatalf("partial history became failed: %+v", h)
		}
	})
	t.Run("complete without usage", func(t *testing.T) {
		view := machineHistoryFixture(t)
		view.Merge.Buckets = nil
		m := WithMachineHistorySnapshot(Model{labelKey: testLabelKey, UsageState: "ready"}, &view)
		page := buildMachineHistoryPage(m)
		if page.Total != "" || page.TotalText != "No usage in this window." || page.ShowTotals {
			t.Fatalf("empty complete history fabricated figures: %+v", page)
		}
	})
	t.Run("failed with last good", func(t *testing.T) {
		model, _ := machineHistoryFixtureModel(t)
		m := WithMachineHistoryStatus(model, true, true)
		page := buildMachineHistoryPage(m)
		if h := machineHistoryFields(m); h.State != "stale" || h.PublicationErrorCode != "cache_read" || !page.ShowTotals || h.CostUSD == nil || math.Abs(*h.CostUSD-0.86) > 1e-9 {
			t.Fatalf("last good totals were discarded: %+v, %+v", h, page)
		}
	})
}

func TestLiveHistoryWindowSeparatesCachedPages(t *testing.T) {
	model, _ := machineHistoryFixtureModel(t)
	at := model.GeneratedAt
	calls := 0
	live := &Live{Ctx: context.Background(), Now: func() time.Time { return at }, Logf: func(string, ...any) {},
		Load:       func() (FileConfig, []string) { return FileConfig{}, nil },
		Build:      func(context.Context, FileConfig) Model { calls++; return model },
		ReadyBytes: func(context.Context, Config, uint64, int64) bool { return true },
	}
	live.ReadRequests()
	h := live.Handler("read-token", "example.test")
	get := func(window string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "http://example.test/read-token/?history_window="+window, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		p, err := io.ReadAll(w.Result().Body)
		if err != nil || w.Code != http.StatusOK {
			t.Fatalf("window %q: %d, %v", window, w.Code, err)
		}
		return string(p)
	}
	if page := get("7d"); calls != 1 || !strings.Contains(page, `data-history-window="7d" aria-current="page"`) {
		t.Fatalf("default window: calls=%d, selected page=%v", calls, strings.Contains(page, `data-history-window="7d" aria-current="page"`))
	}
	page := get("all")
	if calls != 2 || !strings.Contains(page, `data-history-window="all" aria-current="page"`) || !strings.Contains(page, "All history") {
		t.Fatalf("all-history page uses the previous window: calls=%d", calls)
	}
	_ = get("all")
	if calls != 2 {
		t.Fatalf("unchanged window rebuilt the model: calls=%d", calls)
	}
	page = get("not-a-window")
	if calls != 3 || !strings.Contains(page, `data-history-window="7d" aria-current="page"`) {
		t.Fatalf("invalid window did not select seven days: calls=%d", calls)
	}
}
