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
			DoorbellTurns: 2, DoorbellCost: &cost, DoorbellUnpriced: 12, DoorbellMedian: &cost}},
	}
	p := buildCostPage(view, now)
	if len(p.Turns) != 1 || !p.Turns[0].OrMore || p.Turns[0].Share != "" || p.TurnsTotal == nil || !p.TurnsTotal.OrMore {
		t.Fatalf("mixed turn HTML = %+v total %+v", p.Turns, p.TurnsTotal)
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
	want := "5 h 87.5% left, resets 11:00, read 2 min ago"
	if !strings.Contains(text.String(), want) {
		t.Fatalf("text = %q; want %q", text.String(), want)
	}
	page := buildCostPage(view, now)
	if len(page.Limits) != 1 || len(page.Limits[0].Lines) != 1 || page.Limits[0].Lines[0].Text != want {
		t.Fatalf("html = %+v; want %q", page.Limits, want)
	}
	view.Accounts[0].Limits = nil
	text.Reset()
	writeUsage(&text, Model{GeneratedAt: now, Usage: view})
	page = buildCostPage(view, now)
	phrase := "No pre-limit quota reading (terminal status line not wired)"
	if !strings.Contains(text.String(), phrase) || len(page.Limits) != 1 || !strings.Contains(page.Limits[0].Lines[0].Text, phrase) {
		t.Fatalf("missing no-reading phrase; text %q html %+v", text.String(), page.Limits)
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

// A current weekly plan window at 90 percent needs attention just like a
// cap; the active-account-only refinement follows with the account fields.
func TestNearCapIncludesWeeklyPlanWindow(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	resets := now.Add(time.Hour)
	u := ptrFloat(90)
	p := accountNearCap(Model{GeneratedAt: now, Usage: &UsageView{
		Accounts: []AccountUsage{{Key: "claude:/home/.claude", Harness: usage.Claude, Limits: []usage.Limit{{
			Kind: "window", Name: "weekly", UsedPercent: u, WindowMinutes: 10080, ResetsAt: &resets, AsOf: now,
		}}}},
	}}, now)
	if len(p) != 1 || !strings.Contains(p[0].Text, "90%") || !strings.Contains(p[0].Text, "10% left") {
		t.Fatalf("problems = %+v; want one weekly near-cap problem", p)
	}
}
