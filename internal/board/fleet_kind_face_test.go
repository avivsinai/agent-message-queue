package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestFleetKindHeadlineSeparatesMoneyAndInternalTokens(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.Local)
	reset := now.Add(time.Hour)
	used := 75.0
	money := func(n float64) Usage {
		return Usage{Window: usage.Window7d, Fresh: 100, CacheRead: 200, Out: 30, Label: "last 7 d", CostUSD: &n}
	}
	view := &UsageView{
		Fleet: []Usage{money(103)},
		FleetByKind: []FleetKind{
			{Kind: usage.KindSubscription, Usage: []Usage{money(2)}},
			{Kind: usage.KindMetered, Usage: []Usage{money(1)}},
			{Kind: usage.KindInternal, Usage: []Usage{money(99)}},
			{Kind: usage.KindUnknown, Usage: []Usage{money(1)}},
		},
		Accounts:  []AccountUsage{{Key: "anthropic:team", Harness: usage.Claude, Provider: "anthropic", Active: true, Kind: usage.KindSubscription, Limits: []usage.Limit{{Kind: "window", UsedPercent: &used, WindowMinutes: 7 * 24 * 60, ResetsAt: &reset, AsOf: now}}}},
		HeldSince: now.Add(-5 * time.Minute),
	}
	var b strings.Builder
	writeUsage(&b, Model{GeneratedAt: now, Usage: view})
	text := b.String()
	for _, want := range []string{"metered: 7 d $1.00", "internal:", "No dollar total across account kinds", "figures from the last complete read at 11:55; the newest read was partial"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q: %s", want, text)
		}
	}
	if strings.Contains(text, "$103.00") || strings.Contains(text, "$99.00") {
		t.Errorf("combined fleet dollars/internal dollars: %s", text)
	}
	page := buildCostPage(view, now)
	if strings.Contains(page.Headline, "$103.00") || !strings.Contains(page.Headline, "Metered") || !strings.Contains(page.Headline, "Internal") {
		t.Fatalf("HTML headline: %q", page.Headline)
	}
}
