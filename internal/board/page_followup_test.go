package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// x36b.24 / daily page audit: the timer must select the drawing a static old
// publication renders, not patch a different alarm-looking one around it.
func TestFloorStaleSwitchIsServerDrawn(t *testing.T) {
	m := healthFixture(time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC))
	fresh := renderClarityPage(t, m)
	m.PublishedAt, m.Stale = m.PublishedAt.Add(-2*time.Hour), true
	html := renderClarityPage(t, m)
	if !strings.Contains(fresh, `<p class="floor-counts current-only">`) || !strings.Contains(fresh, `<ul class="floor-problems current-only">`) || !strings.Contains(fresh, `<p class="floor-problems-note stale-only">Problems are not known. See the staleness notice above.</p>`) {
		t.Error("a fresh template pre-draws both drawing alternatives for the clock")
	}
	for _, want := range []string{
		`<body class="is-stale-snapshot">`,
		`<p class="view-description stale-facts">Last-known seats, by session.</p>`,
		`<p class="floor-problems-note">Problems are not known. See the staleness notice above.</p>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the static stale drawing lacks %q", want)
		}
	}
	if strings.Contains(html, `<p class="floor-counts current-only">`) || strings.Contains(html, `<ul class="floor-problems current-only">`) || strings.Count(html, `<p class="floor-problems-note"`) != 1 {
		t.Error("the already-stale page must not draw or repeat alarm information")
	}
	if strings.Count(html, `<span class="station-stale-age stale-only">as of 2 h ago</span>`) != 2 {
		t.Error("a plate and its already-open sheet need the same pre-drawn age")
	}
	for _, forbidden := range []string{`floor.querySelectorAll(`, `querySelectorAll(".station.is-stale")`, `.textContent = "as of "`, `health.hidden = old`, `snapshot.classList.toggle(`} {
		if strings.Contains(pageJS, forbidden) {
			t.Errorf("the tick patches Floor content or an auxiliary root: %q", forbidden)
		}
	}
	if !strings.Contains(pageJS, `document.documentElement.classList.toggle("is-stale-snapshot", old)`) {
		t.Error("the only stale toggle is the root class")
	}
	if !strings.Contains(pageCSS, `.is-stale-snapshot .station {`) || !strings.Contains(pageCSS, `.is-stale-snapshot .current-only, .is-stale-snapshot .fleet-health`) {
		t.Error("root CSS must switch plate tone and current alarm visibility together")
	}
}

// x36b.24: keep the rounded elapsed-ages assertion and exact machine-readable datetimes; format configured durations separately below.
// configured window. One account limit lives in the Limits table alone.
func TestConfiguredCutoffAndCostLimitOwnership(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ObligationMaxAge = "90m"
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	question := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", now.Add(-3*time.Hour))
	answer := requestMessage("answer", "answer", "p2p/lead__user", reservedHuman, []string{"lead"}, "owner", now.Add(-2*time.Hour), "ask")
	state := requestSnapshot(question, answer)
	state.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "keep-open", OldestAgeSeconds: (75 * time.Minute).Seconds()}, {Session: "folded", OldestAgeSeconds: (91 * time.Minute).Seconds()}}
	html := renderClarityPage(t, state.Project(cfg, now, "audit"))
	if !strings.Contains(html, `(1 h 30 min)`) || !strings.Contains(html, `keep-open`) {
		t.Error("the exact 90-minute cutoff must keep a 75-minute session separate")
	}

	const limit = "spend cap 17.04 of 63.91 used"
	cost := renderClarityPage(t, Model{Usage: &UsageView{
		Fleet: []Usage{{Window: usage.Window7d}},
		Accounts: []AccountUsage{{
			Key: "claude:/audit/account", Harness: usage.Claude,
			OtherSessions: 1, Other: []Usage{{Window: usage.Window7d, Fresh: 8484, CacheRead: 6}},
			Limits: []usage.Limit{{Kind: "cap", Used: "17.04", Cap: "63.91", Source: "fixture meter"}},
			Detail: "Fixture account coverage note",
		}},
	}})
	if strings.Count(cost, limit) != 1 || !strings.Contains(cost, `<p>`+limit+`</p>`) {
		t.Error("the one account limit must print in the Limits table only")
	}
	if !strings.Contains(cost, "other sessions (1):") || !strings.Contains(cost, "Fixture account coverage note") {
		t.Error("other-session usage and its account note belong next to fleet usage")
	}
}
