package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Board regression: a recorded pi cost was used as the list-price headline.
// The table price for the same tokens is computed independently.
// Review finding: a recorded pi amount suppressed the table lookup. Preserve
// #1666's native cost semantics and add the independent public comparison.
func TestPiRecordedCostAlsoGetsTablePrice(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	const sid = "01a0bb0f-e4c5-7252-9ab1-9528fe62bdfa"
	home := t.TempDir()
	path := filepath.Join(home, "agent", "sessions", "--work-demo--", "2026-11-28T11-00-00-000Z_"+sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	lines := `{"type":"session","version":3,"id":"` + sid + `","timestamp":"2026-11-28T11:00:00.000Z","cwd":"/work/demo"}` + "\n" +
		`{"type":"message","id":"m1","timestamp":"2026-11-28T11:05:00.000Z","message":{"role":"assistant","provider":"fixture","model":"fixture-model","usage":{"input":1000000,"output":0,"cacheRead":0,"cacheWrite":0,"cost":{"total":1,"totalFromProvider":false}}}}` + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	mapping := usage.Mapping{{Harness: usage.Pi, ID: sid}: {Session: "s1", Handle: "worker"}}
	// One million input tokens at $100/M has a list price of $100.
	prices := usage.Prices{AsOf: "2026-11-28", Models: []usage.Price{{Match: "fixture-model", Rates: usage.Rates{Input: 100}}}}
	rep := usage.Read(usage.Config{Homes: map[string][]string{usage.Pi: {home}}, Prices: prices}, now, []string{"/work/demo"}, mapping)
	m := WithUsage(Model{GeneratedAt: now, Roster: []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true}}}}}}, rep, mapping)
	page := buildCostPage(m.Usage, now)
	var text strings.Builder
	writeUsage(&text, m)
	encoded, err := json.Marshal(m.Usage.Fleet[1])
	if err != nil {
		t.Fatal(err)
	}
	if page.Headline != "List-price equivalent: $100.00 in the last 5 h, $100.00 in 7 d." {
		t.Errorf("list-price headline = %q", page.Headline)
	}
	if len(page.Models) != 1 || page.Models[0].Cost != "$100.00 · recorded $1.00 catalog estimate" || len(page.Seats) != 1 || page.Seats[0].Cost != page.Models[0].Cost || page.Seats[0].Cost5h != page.Models[0].Cost || page.Seats[0].Share != "100.0%" {
		t.Errorf("model/seat figures do not keep both independent amounts: %+v %+v", page.Models, page.Seats)
	}
	if strings.Count(text.String(), "$100.00 · recorded $1.00 catalog estimate") != 2 || !strings.Contains(text.String(), "fleet: 5 h $100.00 · 7 d $100.00") {
		t.Errorf("text cost rows do not keep independent totals and figures:\n%s", text.String())
	}
	var wire struct {
		Cost          *float64 `json:"cost_usd"`
		CostKind      string   `json:"cost_kind"`
		ListPriceUSD  *float64 `json:"list_price_usd"`
		ListPriceKind string   `json:"list_price_kind"`
	}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Cost == nil || *wire.Cost != 1 || wire.CostKind != "catalog estimate" || wire.ListPriceUSD == nil || *wire.ListPriceUSD != 100 || wire.ListPriceKind != usage.ListPrice {
		t.Errorf("JSON does not preserve both money pairs: %s", encoded)
	}
	// Review finding: missing a table row must not relabel an event with a
	// recorded amount as natively unpriced. Only public coverage counts it.
	unpricedReport := usage.Read(usage.Config{Homes: map[string][]string{usage.Pi: {home}}}, now, []string{"/work/demo"}, mapping)
	unpricedModel := WithUsage(Model{GeneratedAt: now, Roster: []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true}}}}}}, unpricedReport, mapping)
	unpricedWindow := unpricedModel.Usage.Fleet[1]
	if unpricedWindow.Unpriced != 0 || unpricedWindow.ListPriceUnpriced != 1_000_000 {
		t.Errorf("native/public unpriced counts = %d/%d, want 0/1000000", unpricedWindow.Unpriced, unpricedWindow.ListPriceUnpriced)
	}
	unpricedJSON, err := json.Marshal(unpricedWindow)
	if err != nil {
		t.Fatal(err)
	}
	var unpricedWire struct {
		Unpriced          int64 `json:"unpriced_tokens"`
		ListPriceUnpriced int64 `json:"list_price_unpriced_tokens"`
	}
	if err := json.Unmarshal(unpricedJSON, &unpricedWire); err != nil {
		t.Fatal(err)
	}
	unpricedChip := usageLine(unpricedModel.Roster[0].Agents[0], now)
	if unpricedWire.Unpriced != 0 || unpricedWire.ListPriceUnpriced != 1_000_000 || !strings.Contains(unpricedChip, "$1.00 catalog estimate") || strings.Contains(unpricedChip, "unpriced") {
		t.Errorf("native meaning changed for recorded event without table price: %s; roster %q", unpricedJSON, unpricedChip)
	}
	chip := usageLine(m.Roster[0].Agents[0], now)
	if strings.Count(chip, "$") != 1 || !strings.Contains(chip, "$1.00 catalog estimate") || strings.Contains(chip, "$100.00") {
		t.Errorf("roster chip must keep one native cost figure: %q", chip)
	}
	w := m.Usage.Fleet[1]
	meteredKindRow := fleetWindowFigures([]Usage{w}, false)
	meteredModelRow := textCostRowForKind(usage.KindMetered, w, false)
	meteredSeatRow := costRowForKind(usage.KindMetered, w, true)
	if meteredKindRow != "7 d $1.00 catalog estimate" || meteredModelRow != "$1.00 catalog estimate" || meteredSeatRow != "$1.00 catalog estimate" {
		t.Errorf("metered rows lost their native figure: %q %q %q", meteredKindRow, meteredModelRow, meteredSeatRow)
	}
	partial := w
	partial.Partial = true
	if got := costRowForKind(usage.KindUnknown, partial, true); got != "$100.00 or more · recorded $1.00 catalog estimate" {
		t.Errorf("lower bound must follow list price before recorded cost: %q", got)
	}
	// Review of PR #2029: an HTML model row marks its lower bound once.
	models := []ModelUsage{{Model: "fixture-model", Harness: usage.Pi, Usage: []Usage{partial}}}
	untyped := buildCostPage(&UsageView{Fleet: []Usage{partial}, FleetModels: models}, now)
	metered := buildCostPage(&UsageView{Fleet: []Usage{partial}, FleetByKind: []FleetKind{{
		Kind: usage.KindMetered, Usage: []Usage{partial}, Models: models,
	}}}, now)
	if len(untyped.Models) != 1 || untyped.Models[0].Cost != "$100.00 or more · recorded $1.00 catalog estimate" || untyped.Models[0].OrMore {
		t.Errorf("partial untyped model row = %+v, want one bound in the list-price figure", untyped.Models)
	}
	if len(metered.Models) != 1 || metered.Models[0].Cost != "$1.00 catalog estimate" || !metered.Models[0].OrMore {
		t.Errorf("partial metered model row = %+v, want the native figure and its bound marker", metered.Models)
	}
}
