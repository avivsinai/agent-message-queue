package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// x36b.24 / daily page audit: the timer selects the one server-drawn stale
// view through the root class instead of separately repairing the Floor.
func TestFloorStaleSwitchIsServerDrawn(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	m := healthFixture(now)
	m.Stations[0].Says = "a current agent note"
	fresh := renderClarityPage(t, m)
	for _, want := range []string{
		`<html lang="en">`,
		`<p class="snapshot-stale is-stale" role="alert" hidden>`,
		`<span id="page-age" class="current-only"></span>`,
		`<p class="floor-counts current-only">`,
		`<ul class="floor-problems current-only">`,
		`<p class="floor-problems-note stale-only">Problems are not known. See the staleness notice above.</p>`,
	} {
		if !strings.Contains(fresh, want) {
			t.Errorf("fresh template lacks the fact %q for the timer switch", want)
		}
	}
	if strings.Contains(pageHTML, `<body class="{{if .Stale}}`) || !strings.Contains(fresh, `as of `+m.PublishedAt.Local().Format("Jan 2, 15:04 MST")+`</span>`) {
		t.Error("the root stays fresh and plate time remains the publication clock, not an elapsed age")
	}
	if !strings.Contains(pageJS, `document.documentElement.classList.toggle("is-stale-snapshot", old)`) {
		t.Error("the only stale toggle is on documentElement")
	}
	for _, forbidden := range []string{`floor.querySelectorAll(`, `querySelectorAll(".station.is-stale")`, `.textContent = "as of "`, `health.hidden = old`, `snapshot.classList.toggle(`} {
		if strings.Contains(pageJS, forbidden) {
			t.Errorf("the timer patches a Floor element or secondary root: %q", forbidden)
		}
	}
	if !strings.Contains(pageCSS, `.is-stale-snapshot .station {`) || !strings.Contains(pageCSS, `.is-stale-snapshot .current-only, .is-stale-snapshot .fleet-health`) {
		t.Error("the root selects plate tone and current alarm visibility together")
	}

	m.PublishedAt, m.Stale = m.PublishedAt.Add(-2*time.Hour), true
	html := renderClarityPage(t, m)
	for _, want := range []string{
		`<html lang="en" class="is-stale-snapshot">`,
		`<p class="snapshot-stale is-stale" role="alert">STALE: published 2 h ago`,
		`<p class="view-description stale-facts">Last-known seats, by session.</p>`,
		`<label class="search">Search Floor`,
		`<p class="floor-problems-note">Problems are not known. See the staleness notice above.</p>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("static stale drawing lacks %q", want)
		}
	}
	if !strings.Contains(html, `<section class="floor-session" aria-labelledby="floor-s1">`) || strings.Contains(html, `s1 <span class="stage-count">1 seat</span></div>`) {
		t.Error("stale floor sessions must not become heading text")
	}
	if strings.Contains(html, `<p class="floor-counts current-only">`) || strings.Contains(html, `<ul class="floor-problems current-only">`) || strings.Count(html, `<p class="floor-problems-note"`) != 1 {
		t.Error("a static stale page does not render the retired alarm drawing")
	}
	wantAge := "as of " + m.PublishedAt.Local().Format("Jan 2, 15:04 MST")
	if strings.Count(html, `<span class="station-stale-age stale-only">`+wantAge+`</span>`) != 2 {
		t.Error("the plate and its open sheet have the same fixed time, with no stray age grid cell")
	}
}

// x36b.24: configured time is not a rounded elapsed age; Cost Limits owns one
// limit, while other-session coverage stays under the fleet disclosure.
func TestConfiguredCutoffAndCostLimitOwnership(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{{"90m", "1 h 30 min"}, {"336h", "14 d"}, {"36h", "1 d 12 h"}} {
		if got := formatConfiguredDuration(tc.raw); got != tc.want {
			t.Errorf("configured %s = %q, want %q", tc.raw, got, tc.want)
		}
	}
	cfg := DefaultConfig()
	cfg.ObligationMaxAge = "90m"
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	question := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", now.Add(-3*time.Hour))
	answer := requestMessage("answer", "answer", "p2p/lead__user", reservedHuman, []string{"lead"}, "owner", now.Add(-2*time.Hour), "ask")
	state := requestSnapshot(question, answer)
	state.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "keep-open", OldestAgeSeconds: (75 * time.Minute).Seconds()}, {Session: "folded", OldestAgeSeconds: (91 * time.Minute).Seconds()}}
	html := renderClarityPage(t, state.Project(cfg, now, "audit"))
	if !strings.Contains(html, `(1 h 30 min)`) || !strings.Contains(html, `keep-open`) {
		t.Error("the 90m cutoff still separates 75m and folds 91m")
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
		t.Error("the same account limit must print only in the Limits table")
	}
	if !strings.Contains(cost, "other sessions (1):") || !strings.Contains(cost, "Fixture account coverage note") {
		t.Error("other-session usage and its note remain under fleet usage")
	}
}
