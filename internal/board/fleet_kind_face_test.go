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
	weeklyUsed, fiveHourUsed := 75.0, 99.0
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
		Accounts: []AccountUsage{{
			Key: "anthropic:team", Harness: usage.Claude, Provider: "anthropic", Active: true, Kind: usage.KindSubscription,
			Limits: []usage.Limit{
				{Kind: "window", Bucket: "claude", Name: "weekly", UsedPercent: &weeklyUsed, ResetsAt: &reset, AsOf: now},
				{Kind: "window", Bucket: "claude", Name: "5h", UsedPercent: &fiveHourUsed, ResetsAt: &reset, AsOf: now},
			},
		}},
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
	// 5hnf visual review: quota needs a labeled severity and one figure per window.
	page := renderClarityPage(t, Model{GeneratedAt: now, Usage: view})
	_, cost, found := strings.Cut(page, `id="usage"`)
	cost, _, _ = strings.Cut(cost, `data-view="health"`)
	if !found || strings.Contains(cost, "$103.00") || strings.Contains(cost, "$99.00") {
		t.Fatal("Cost page missing or includes a combined or internal dollar amount")
	}
	at := 0
	// The account limits sit in the total card below the kinds table, each
	// window once with what is left and its severity, in one total card.
	for _, want := range []string{
		`scope="col" class="usage-num">5 h`, `scope="col" class="usage-num">7 d`, `scope="row">Subscription`, `scope="row">Metered`,
		`scope="row">Internal`, `scope="row">Unknown`, `<div class="usage-limit-who">Anthropic `,
		`<div class="usage-limit-text">Claude weekly 75% used, resets `, "25% left", "Low", `<div class="usage-limit-text">Claude 5 h 99% used, resets `, "1% left", "Critical",
	} {
		next := strings.Index(cost[at:], want)
		if next < 0 {
			t.Fatalf("missing or out of order in Cost view: %q", want)
		}
		at += next + len(want)
	}
}
