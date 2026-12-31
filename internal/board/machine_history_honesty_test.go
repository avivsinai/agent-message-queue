package board

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func renderedMachineHistory(t *testing.T, model Model) string {
	t.Helper()
	var page bytes.Buffer
	if err := WriteHTML(&page, model, "sync"); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	// The total card holds the machine block; a history with no total and
	// no sentence to print has no machine block in it.
	start := strings.Index(html, `class="card usage-total"`)
	end := strings.Index(html, `id="usage-models"`)
	if start < 0 || end < 0 || end <= start {
		t.Fatalf("machine section missing from page")
	}
	return html[start:end]
}

func TestMachineHistoryUnavailableTotalsAreNull(t *testing.T) {
	for _, state := range []string{"reading", "pending", "failed", "stale"} {
		history := MachineHistory{Enabled: true, State: state, Window: "7d",
			Hourly: []MachineHistoryHour{}, Models: []MachineHistoryModel{}, Seats: []MachineHistorySeat{},
			Other: []MachineHistorySeat{}, Projects: []MachineHistoryProject{},
			Pass: MachineHistoryPass{State: state, ErrorCodes: []string{}}, ErrorCodes: []string{}}
		encoded, err := json.Marshal(history)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{`"token_total":null`, `"cost_usd":null`, `"unpriced_tokens":null`} {
			if !strings.Contains(string(encoded), field) {
				t.Errorf("%s JSON totals = %s", state, encoded)
			}
		}
		page := buildMachineHistoryPage(Model{MachineHistory: &history})
		if page.ShowTotals || page.Tokens != "" || page.Components != "" {
			t.Fatalf("%s fabricated a total: %+v", state, page)
		}
		var text strings.Builder
		writeMachineHistory(&text, history)
		html := renderedMachineHistory(t, Model{MachineHistory: &history})
		for _, face := range []string{text.String(), html} {
			for _, fake := range []string{"0 tokens", "input 0", "unpriced 0", "$0.00"} {
				if strings.Contains(face, fake) {
					t.Errorf("%s rendered %q as data: %s", state, fake, face)
				}
			}
		}
		if !strings.Contains(text.String(), state) {
			t.Errorf("%s text lost its state: %q", state, text.String())
		}
	}
}

func TestMachineHistoryPriceLabels(t *testing.T) {
	for _, tc := range []struct {
		count int64
		want  string
	}{{128_830, "129k"}, {1_250_000_000, "1.2B"}, {1_001, "1k"}} {
		if got := machineTokens(tc.count); got != tc.want {
			t.Errorf("machineTokens(%d) = %q, want %q", tc.count, got, tc.want)
		}
	}
	free := 0.0
	for _, tc := range []struct {
		name string
		cost *float64
		want string
	}{{"unpriced", nil, "21k tokens with no price"}, {"explicit zero", &free, "$0.00 + 21k tokens with no price"}} {
		rows := machineModelRows([]MachineHistoryModel{{Model: "demo", Harness: "pi", CostUSD: tc.cost,
			Tokens: MachineTokens{Input: 20_800, Total: 20_800}, Unpriced: 20_800}})
		if rows[0].Cost != tc.want {
			t.Errorf("%s cost = %q, want %q", tc.name, rows[0].Cost, tc.want)
		}
	}
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	unpriced := projectMachineHistory(usage.HistoryMerge{Buckets: []usage.HistoryBucket{{Time: now, Model: "demo", Harness: "pi",
		Counts: usage.Counts{In: 20_800, Unpriced: 20_800}}}}, completeHistoryPass(now), now, "7d", nil, TeamView{}, "", testLabelKey)

	page := buildMachineHistoryPage(Model{MachineHistory: &unpriced})
	// The big figure is a dash, never a word; the sentence beside it names the tokens.
	if page.Total != "" || page.TotalText != "21k tokens with no price" || strings.Contains(page.Total, "$0.00") {
		t.Fatalf("unpriced-only headline = %q, no-price note = %q", page.Total, page.TotalText)
	}
	html := renderedMachineHistory(t, Model{MachineHistory: &unpriced})
	if !strings.Contains(html, `class="usage-price-kind">No price`) {
		t.Fatal("model with no price and recorded tokens lacks its label")
	}
}

func TestMachineHistoryHeadlineSeparatesNoPriceTokens(t *testing.T) {
	model, _ := machineHistoryFixtureModel(t)
	page := buildMachineHistoryPage(model)
	if page.Total != "$0.86" || page.TotalText != "list-price equivalent, 21k tokens with no price" || strings.Contains(page.Total, "tokens") {
		t.Fatalf("headline mixed dollars and no-price tokens: %+v", page)
	}
}

func TestMachineHistoryTextProjectsKeepUnpricedBesideZero(t *testing.T) {
	model, _ := machineHistoryFixtureModel(t)
	var text strings.Builder
	writeMachineHistory(&text, machineHistoryFields(model))
	if !strings.Contains(text.String(), "\n    blue: 27k tokens; $0.00 + 21k tokens with no price\n") {
		t.Fatalf("project text dropped its known zero or no-price tokens: %q", text.String())
	}
	if strings.Contains(text.String(), "tokens unpriced") {
		t.Fatalf("project text uses inconsistent no-price wording: %q", text.String())
	}
	if html := renderedMachineHistory(t, model); !strings.Contains(html, "$0.00 &#43; 21k tokens with no price") {
		t.Fatal("HTML By project dropped explicit zero or no-price tokens")
	}
}

func TestMachineHistoryFullIndexWarning(t *testing.T) {
	model, _ := machineHistoryFixtureModel(t)
	history := machineHistoryFields(model)
	history.Full = true
	model.MachineHistory = &history
	page := buildMachineHistoryPage(model)
	if page.FullLabel != "History index full: new sessions are not counted." {
		t.Fatalf("full-index headline = %q", page.FullLabel)
	}
	html := renderedMachineHistory(t, model)
	warning := strings.Index(html, "History index full: new sessions are not counted.")
	disclosure := strings.Index(html, "<summary>History status</summary>")
	if warning < 0 || disclosure < 0 || warning > disclosure {
		t.Fatalf("full-index warning is not outside History status")
	}
	var text strings.Builder
	writeMachineHistory(&text, history)
	if !strings.Contains(text.String(), "History index full: new sessions are not counted.") {
		t.Fatalf("full-index text warning missing: %q", text.String())
	}
}
