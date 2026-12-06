package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestTurnTotalSeparatesKindsAndKeepsOwnerBounds(t *testing.T) {
	estimate, metered := 80.0, 20.0
	us := func(cost *float64) []Usage {
		return []Usage{{Window: usage.Window7d, Fresh: 2, CostUSD: cost, Label: "last 7 d"}}
	}
	v := &UsageView{Fleet: us(&estimate), FleetByKind: []FleetKind{{Kind: usage.KindSubscription, Usage: us(&estimate)}, {Kind: usage.KindMetered, Usage: us(&metered)}}, Accounts: []AccountUsage{
		{Key: "openai:sub", Harness: usage.Codex, Kind: usage.KindSubscription, Active: true, Workers: []WorkerUsage{{Session: "a", Handle: "subscription", Usage: us(&estimate)}}},
		{Key: "openai:meter", Harness: usage.Codex, Kind: usage.KindMetered, Active: true, Workers: []WorkerUsage{{Session: "b", Handle: "metered", Usage: us(&metered)}}, Other: us(&metered), OtherSessions: 1},
	}, SeatTurns: []SeatTurns{
		{Session: "a", Handle: "subscription", DoorbellTurns: 1, DoorbellCost: &estimate, DoorbellMedian: &estimate, OwnerTurns: 1, OwnerCost: &estimate},
		{Session: "b", Handle: "metered", DoorbellTurns: 1, DoorbellCost: &metered, DoorbellMedian: &metered, OwnerUnpriced: 5},
	}}
	page := buildCostPage(v, time.Time{})
	if page.TurnsTotal == nil || strings.Contains(page.TurnsTotal.Cost, "$100.00") || !strings.Contains(page.TurnsTotal.Cost, "80.00") || !strings.Contains(page.TurnsTotal.Cost, "20.00") || !strings.Contains(page.TurnsTotal.Cost, "lower bound") {
		t.Errorf("mixed turn total = %+v", page.TurnsTotal)
	}
	if !strings.Contains(page.Turns[0].Owner, "$80.00") || !strings.Contains(page.Turns[1].Cost, "lower bound") {
		t.Errorf("individual owner amount and bound: %+v", page.Turns)
	}
	var text strings.Builder
	writeTurnsLine(&text, v, "7d")
	if !strings.Contains(text.String(), "metered $20.00") || !strings.Contains(text.String(), "lower bound") {
		t.Errorf("text total = %s", text.String())
	}
	other := page.Seats[len(page.Seats)-1]
	if !strings.Contains(other.Meta, "openai:meter") || !strings.Contains(other.Meta, "metered") {
		t.Errorf("unattributed row not labeled: %+v", other)
	}
	seen := DigestFacts(Acquisition{Usage: v})
	v.FleetModels = []ModelUsage{{Model: "m", Usage: us(&estimate)}}
	before := DigestFacts(Acquisition{Usage: v})
	v.FleetModels[0].Usage[0].WindowTo = v.FleetModels[0].Usage[0].WindowTo.Add(time.Minute)
	if before != DigestFacts(Acquisition{Usage: v}) {
		t.Error("trailing clock changed fact digest")
	}
	if before == seen {
		t.Error("model spend disappeared without new digest")
	}
}

func (r pageTurnRow) DoorbellCost() string { return r.Cost }
