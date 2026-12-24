package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Review of lf55: preserve provider-grouped typed accounts and alert turns
// after B2's kind split, and never turn internal token facts into money.
func TestTypedKindFaceKeepsIdentityTurnsAndTokenRows(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	price := 4.5
	us := []Usage{{Window: usage.Window5h, Fresh: 15, Out: 1, CostUSD: &price}, {Window: usage.Window7d, Fresh: 20, Out: 2, CostUSD: &price}}
	view := &UsageView{Fleet: us, FleetByKind: []FleetKind{{Kind: usage.KindSubscription, Usage: us}, {Kind: usage.KindInternal, Usage: us}}, Accounts: []AccountUsage{
		{Key: "internal@/demo/pi", Provider: "internal", Harness: usage.Pi, Kind: usage.KindInternal, Workers: []WorkerUsage{{Handle: "worker", Session: "demo", Usage: us}}, Other: us, OtherSessions: 1, Models: []ModelUsage{{Model: "shared-model", Harness: usage.Pi, Usage: us}}},
		{Key: "openai@/demo/home", Provider: "openai", Harness: usage.Codex, Kind: usage.KindSubscription, Label: "Current Team", Active: true, ActiveHomes: []string{"/demo/home"}},
	}, FleetModels: []ModelUsage{{Model: "shared-model", Harness: usage.Pi, Usage: us}}, SeatTurns: []SeatTurns{{Handle: "worker", Session: "demo", DoorbellTurns: 2, DoorbellCost: &price, OwnerUnpriced: 9}}}
	var b strings.Builder
	writeUsage(&b, Model{Usage: view, GeneratedAt: now})
	text := b.String()
	for _, want := range []string{"openai:\n", "Current Team", "active in home", "openai@/demo/home", "alert turns, 7d: 2 turns; mixed-kind cost withheld"} {
		if !strings.Contains(text, want) {
			t.Errorf("grouped usage lacks %q:\n%s", want, text)
		}
	}
	page := buildCostPage(view, now)
	if len(page.Seats) != 2 || len(page.Models) != 1 || page.Models[0].Share != "" || strings.Contains(page.Models[0].Cost, "$") || page.Models[0].Fresh != "20" || page.Models[0].Output != "2" {
		t.Fatalf("internal seats/models = seats%+v models%+v", page.Seats, page.Models)
	}
	for _, row := range page.Seats {
		if strings.Contains(row.Cost, "$") || strings.Contains(row.Cost5h, "$") || row.Share != "" {
			t.Errorf("internal token row carries money/share: %+v", row)
		}
	}
}

func TestWeeklyQuotaAndPreLimitFallback(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	reset := now.Add(6 * 24 * time.Hour)
	pct := 95.0
	limit := usage.Limit{Kind: "window", Name: "seven_day", WindowMinutes: 10080, AsOf: now, ResetsAt: &reset, UsedPercent: &pct, Source: appServer}
	limit.ProjectedRunout = projectedRunout(limit)
	a := AccountUsage{Key: "openai:team", Provider: "openai", Harness: usage.Codex, Kind: usage.KindSubscription, Active: true, Limits: []usage.Limit{limit}}
	us := []Usage{{Window: usage.Window7d, Out: 92, Unpriced: 92}}
	view := &UsageView{Fleet: us, FleetByKind: []FleetKind{{Kind: usage.KindSubscription, Usage: us}}, Accounts: []AccountUsage{a}}
	page := buildCostPage(view, now)
	// The account's limit in the total card carries the current quota and its meter.
	if len(page.Limits) != 1 || page.Limits[0].Account != "OpenAI" || len(page.Limits[0].Lines) == 0 || page.Limits[0].Lines[0].Remaining == nil ||
		page.Limits[0].Lines[0].Remaining.Label() != "5% left" || !strings.HasPrefix(page.Limits[0].Lines[0].Text, "168 h window 5% left, resets ") {
		t.Fatalf("page lacks current quota: %+v", page.Limits)
	}
	var b strings.Builder
	writeUsage(&b, Model{Usage: view, GeneratedAt: now})
	if strings.Count(b.String(), "may run out") != 1 || !strings.Contains(b.String(), "5% left") || strings.Contains(b.String(), "of the window") || strings.Contains(b.String(), "$0.00") || !strings.Contains(b.String(), "7 d no price") {
		t.Errorf("weekly projection, remaining percent, or unpriced facts: %s", b.String())
	}
	if len(page.Kinds) != 1 || !strings.Contains(page.Kinds[0].Note, "7 d · 92 tokens unpriced") {
		t.Fatalf("unpriced output tokens disappear: %+v", page.Kinds)
	}

	a.Active = false
	view.Accounts = []AccountUsage{a}
	if p := accountNearCap(withTestLabelKeyModel(Model{Usage: view}), now); len(p) != 0 {
		t.Fatalf("inactive typed account warned: %+v", p)
	}
	a.Active = true
	a.Limits[0].ResetsAt = nil
	view.Accounts = []AccountUsage{a}
	if p := accountNearCap(withTestLabelKeyModel(Model{Usage: view}), now); len(p) != 0 {
		t.Fatalf("weekly reading without reset warned: %+v", p)
	}
	a = AccountUsage{Key: "claude:team", Harness: usage.Claude, Kind: usage.KindSubscription, Active: true, Limits: []usage.Limit{{Kind: "reached", Name: "five_hour", AsOf: now}}}
	view.Accounts = []AccountUsage{a}
	page = buildCostPage(view, now)
	fallback := "Claude does not send its plan use to the board yet."
	if len(page.Limits) != 1 || strings.Count(page.Limits[0].Lines[0].Text+page.Limits[0].Lines[1].Text, fallback) != 1 {
		t.Fatalf("rejection joins the terminal-relay fallback: %+v", page.Limits)
	}
}
