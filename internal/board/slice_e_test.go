package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// A turn mixing priced and unpriced responses is a cost lower bound, not
// a complete share of its seat's priced total.
func TestMixedUnpricedAlertTurnWithholdsCompleteShare(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	cost := 0.02
	view := &UsageView{
		Fleet: []Usage{{Window: usage.Window7d, CostUSD: &cost}},
		Accounts: []AccountUsage{{Key: "claude:/home/.claude", Harness: usage.Claude,
			Workers: []WorkerUsage{{Session: "session-1", Handle: "seat-1", Usage: []Usage{{Window: usage.Window7d, CostUSD: &cost}}}}}},
		SeatTurns: []SeatTurns{{Session: "session-1", Handle: "seat-1",
			DoorbellTurns: 2, DoorbellCost: &cost, DoorbellListPriceCost: &cost, OwnerUnpriced: 12, DoorbellMedian: &cost, DoorbellListPriceMedian: &cost}},
	}
	p := buildCostPage(view, now)
	if len(p.Turns) != 1 || !p.Turns[0].OrMore || p.Turns[0].Share != "" || p.TurnsTotal == nil || !p.TurnsTotal.OrMore {
		t.Fatalf("mixed turn HTML = %+v total %+v", p.Turns, p.TurnsTotal)
	}
	view.SeatTurns[0].OwnerUnpriced = 0
	view.SeatTurns[0].DoorbellUnpriced = 12
	p = buildCostPage(view, now)
	if len(p.Turns) != 1 || !p.Turns[0].OrMore || p.Turns[0].Share != "" || p.TurnsTotal == nil || !p.TurnsTotal.OrMore {
		t.Fatalf("doorbell-mixed turn HTML = %+v total %+v", p.Turns, p.TurnsTotal)
	}
	var text strings.Builder
	writeTurnsLine(&text, view, "7 d")
	if !strings.Contains(text.String(), "at least") || strings.Contains(text.String(), "% of fleet") {
		t.Fatalf("mixed turn text = %q; want lower bound and no fleet share", text.String())
	}
}

func TestClaudeStatuslineFaceShowsRemaining(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	used := 12.5
	reset := now.Add(time.Hour)
	view := &UsageView{Fleet: []Usage{{Window: usage.Window7d}}, Accounts: []AccountUsage{{Key: "claude:/home/.claude", Harness: usage.Claude, Limits: []usage.Limit{{
		Kind: "window", Name: "five_hour", Source: "claude-statusline", UsedPercent: &used, WindowMinutes: 300, ResetsAt: &reset, AsOf: now.Add(-2 * time.Minute),
	}}}}}
	var text strings.Builder
	writeUsage(&text, Model{GeneratedAt: now, Usage: view})
	want := "5 h 88% left, resets 11:00, read 2 min ago"
	if !strings.Contains(text.String(), want) {
		t.Fatalf("text = %q; want %q", text.String(), want)
	}
	page := buildCostPage(view, now)
	if len(page.Limits) != 1 || len(page.Limits[0].Lines) != 1 || page.Limits[0].Lines[0].Text != want {
		t.Fatalf("html = %+v; want %q", page.Limits, want)
	}
	view.Accounts[0].Limits[0].Source = "claude-stream"
	streamWant := "5 h 88% left, resets 11:00, from Claude stream, read 2 min ago"
	text.Reset()
	writeUsage(&text, Model{GeneratedAt: now, Usage: view})
	page = buildCostPage(view, now)
	if !strings.Contains(text.String(), streamWant) || page.Limits[0].Lines[0].Text != streamWant {
		t.Fatalf("stream source missing; text %q html %+v", text.String(), page.Limits)
	}
	view.Accounts[0].Limits = nil
	text.Reset()
	writeUsage(&text, Model{GeneratedAt: now, Usage: view})
	page = buildCostPage(view, now)
	// The text face keeps its words; the page says it in plain words.
	phrase, pagePhrase := "No pre-limit quota reading (terminal status line not wired; use AMQ claude-print or pipe Claude rate_limit_event lines to amq-board statusline)", "Claude does not send its plan use to the board yet."
	if !strings.Contains(text.String(), phrase) || len(page.Limits) != 1 || page.Limits[0].Lines[0].Text != pagePhrase {
		t.Fatalf("missing no-reading phrase; text %q html %+v", text.String(), page.Limits)
	}
	view.Accounts[0].Limits = []usage.Limit{{Kind: "unknown", Reason: "limit unknown (status line relay off)"}}
	text.Reset()
	writeUsage(&text, Model{GeneratedAt: now, Usage: view})
	page = buildCostPage(view, now)
	if !strings.Contains(text.String(), phrase) || len(page.Limits) != 1 || page.Limits[0].Lines[0].Text != pagePhrase {
		t.Fatalf("unknown relay status lacks no-reading phrase; text %q html %+v", text.String(), page.Limits)
	}
}

// A partially read account with no other session has no fabricated "0"
// sessions row; the file budget carries its bound as it did before.
func TestNoOtherSessionOmitsTextRow(t *testing.T) {
	view := &UsageView{Accounts: []AccountUsage{{
		Key: "claude:/home/.claude", Harness: usage.Claude, OtherSessions: 0,
		Partial: true, Detail: "partial: 66 of 336 files",
	}}}
	var b strings.Builder
	writeUsage(&b, Model{GeneratedAt: time.Now(), Usage: view})
	if strings.Contains(b.String(), "other sessions in this project") {
		t.Fatalf("zero other session row: %s", b.String())
	}
}

// // A current weekly plan window at 90 percent needs attention just like a
// cap; retained inactive accounts do not raise an active-account alert.
func TestNearCapIncludesWeeklyPlanWindow(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	resets := now.Add(time.Hour)
	u := ptrFloat(90)
	view := &UsageView{Accounts: []AccountUsage{{
		Key: "claude:/home/.claude", Harness: usage.Claude, Active: true,
		Limits: []usage.Limit{{Kind: "window", Name: "weekly", UsedPercent: u, WindowMinutes: 10080, ResetsAt: &resets, AsOf: now}},
	}}}
	p := accountNearCap(withTestLabelKeyModel(Model{GeneratedAt: now, Usage: view}), now)
	if len(p) != 1 || !strings.Contains(p[0].Text, "90%") || !strings.Contains(p[0].Text, "10% left") {
		t.Fatalf("problems = %+v; want one weekly near-cap problem", p)
	}
	view.Accounts[0].Active = false
	view.Accounts[0].RemoteKey = "an-older-login"
	if p := accountNearCap(withTestLabelKeyModel(Model{GeneratedAt: now, Usage: view}), now); len(p) != 0 {
		t.Fatalf("inactive account near-cap problems = %+v; want none", p)
	}
}

func TestAccountKindFacesAndRunout(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	local := func(hour int) *time.Time { v := time.Date(2026, 12, 6, hour, 0, 0, 0, time.Local); return &v }
	window := func(window string, label string) Usage {
		return Usage{Window: window, Fresh: 100, CacheRead: 200, Out: 30, Label: label}
	}
	five, weekly := window(usage.Window5h, "5 h window"), window(usage.Window7d, "7 d window")
	price := 4.5
	weekly.CostUSD = &price
	weekly.Unpriced = 100
	weekly.Partial = true
	used := 50.0
	view := &UsageView{Fleet: []Usage{five, weekly}, Accounts: []AccountUsage{
		{Key: "anthropic:old-login", Harness: usage.Claude, Provider: "anthropic", RemoteKey: "old", OtherSessions: 1, Other: []Usage{weekly}},
		{Key: "internal@/h/.pi", Harness: usage.Pi, Provider: "internal", Label: "Internal GPU", Active: true, Kind: usage.KindInternal, Workers: []WorkerUsage{{Usage: []Usage{five, weekly}}}},
		{Key: "anthropic:current", Harness: usage.Claude, Provider: "anthropic", Label: "Team", Active: true, Kind: usage.KindSubscription, ActiveHomes: []string{"/h/.claude"}, OtherSessions: 1, Other: []Usage{five, weekly}, Limits: []usage.Limit{{Kind: "window", Source: "claude-statusline", Name: "weekly", UsedPercent: &used, WindowMinutes: 10080, ResetsAt: local(15), ProjectedRunout: local(12), AsOf: now}}},
		{Key: "anthropic@/h/.claude#unattributed", Harness: usage.Claude, Provider: "anthropic", Unattributed: true, OtherSessions: 1, Other: []Usage{weekly}},
	}}
	var b strings.Builder
	writeUsage(&b, Model{GeneratedAt: now, Usage: view})
	text := b.String()
	t.Log(text)
	for _, want := range []string{
		"Internal GPU", "internal@/h/.pi", "100 fresh, 200 cached, 30 output tokens",
		"Team", "active in .claude", "Estimated list-price equivalent · not billed · 7 d window $4.50  + 100 tokens unpriced or more",
		"unattributed", "inactive", "may run out 12:00", "resets 15:00",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	internalStart := strings.Index(text, "  internal:\n")
	if internalStart < 0 {
		t.Fatalf("internal group missing: %s", text)
	}
	internalEnd := strings.Index(text[internalStart:], "cost (")
	if internalEnd < 0 {
		internalEnd = len(text) - internalStart
	}
	if strings.Contains(text[internalStart:internalStart+internalEnd], "unpriced") || strings.Contains(text[internalStart:internalStart+internalEnd], "$") {
		t.Errorf("internal account shows a price or unpriced warning: %s", text)
	}
	if strings.Count(text, "may run out") != 1 {
		t.Fatalf("runout lines = %d, want exactly one\n%s", strings.Count(text, "may run out"), text)
	}
	page := buildCostPage(view, now)
	var html string
	for _, l := range page.Limits {
		html += l.Account + " · " + l.State + " "
		for _, line := range l.Lines {
			html += line.Text + " "
		}
	}
	// The page names accounts without their keys: the key is a config detail.
	if strings.Contains(html, "anthropic:current") {
		t.Errorf("html shows an account key: %s", html)
	}
	for _, want := range []string{"Team · signed in now", "Anthropic · unattributed", "Estimated list-price equivalent · not billed"} {
		want = strings.ToLower(want)
		if !strings.Contains(strings.ToLower(html), want) {
			t.Errorf("html lacks %q: %s", want, html)
		}
	}
}
