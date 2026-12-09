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

// x36b.25 / page-pass-2: the Floor HTML view caps visible problems at five in
// Check's severity order, keeps text and check uncapped, folds failed-source
// command/timestamps into Details, and prints the Not measured setup note once.
func TestFloorProblemCapSeverityAndSetupNote(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	t.Run("CapsAtFiveInCheckSeverityOrderAndLeavesTextUncapped", func(t *testing.T) {
		cfg := DefaultConfig()
		m := Model{
			Config:      cfg,
			GeneratedAt: now,
			PublishedAt: now.Add(-time.Minute),
			Sources: []SourceView{{
				Name: "github", Status: StatusDegraded, ReadFailed: true,
				ObservedAt: now.Add(-12 * time.Minute),
				Detail:     "gh pr list --json number: HTTP 403",
			}},
			Stations: []Station{
				{Session: "s1", Handle: "stall-a", State: StationStalled, StateWhy: "unread 40m"},
				{Session: "s1", Handle: "stall-b", State: StationStalled, StateWhy: "unread 35m"},
				{Session: "s1", Handle: "at-cap", State: StationLimit, StateWhy: "limit reached", Now: []string{"card-cap"}},
				{Session: "s1", Handle: "prompted", State: StationDialog, Dialog: &SeatDialog{State: "open", OpenedAt: now.Add(-10 * time.Minute), What: "Bash"}, StateWhy: "prompt open"},
			},
			Columns: []ColumnView{{ID: ColumnInFlight, Cards: []Card{
				{ID: "card-cap", Title: "Capped task", Stage: StageInProgress},
				{ID: "card-door", Title: "One-way migration", Stage: StageInReview,
					Refs: []Ref{{Kind: RefBead, ID: "demo-door"}},
					Items: []Item{{
						Ref:       Ref{Kind: RefBead, ID: "demo-door"},
						BeadCards: &BeadCards{Door: DoorOneWay},
					}}},
			}}},
			Flow: []StageView{{ID: StageInReview, Title: "In review", CardIDs: []string{"card-door"}}},
			Asks: []Ask{
				{Key: "req-news", Kind: "question", Subject: "Status update", From: Participant{Handle: "lead"}, Owner: Participant{Session: "s1", Handle: "stall-a"}, NewsBy: now.Add(-20 * time.Minute)},
				{Key: "req-reply", Kind: "question", Subject: "Approve plan", From: Participant{Handle: "lead"}, Owner: Participant{Session: "s1", Handle: "stall-b"}, ReplyBy: now.Add(-20 * time.Minute)},
			},
		}

		problems, err := Check(m, cfg, now)
		if err != nil {
			t.Fatalf("Check failed: %v", err)
		}
		wantOrder := []ProblemKind{
			ProblemDoorWithoutGo,
			ProblemSourceFailed,
			ProblemSeatWaitsOnDialog,
			ProblemSeatAtLimit,
			ProblemSeatStalled,
			ProblemSeatStalled,
			ProblemReplyOverdue,
			ProblemNewsOverdue,
		}
		if len(problems) != len(wantOrder) {
			t.Fatalf("Check returned %d problems, want %d: %+v", len(problems), len(wantOrder), problems)
		}
		for i, want := range wantOrder {
			if problems[i].Kind != want {
				t.Fatalf("Check problem[%d] = %s, want %s (full: %+v)", i, problems[i].Kind, want, problems)
			}
		}

		// Text view stays uncapped and prints all 8 problems in Check order.
		var textBuf strings.Builder
		if err := WriteText(&textBuf, m); err != nil {
			t.Fatalf("WriteText failed: %v", err)
		}
		text := textBuf.String()
		for _, p := range problems {
			if !strings.Contains(text, problemLabel(p.Kind)+":") {
				t.Errorf("text Floor missing problem %s", p.Kind)
			}
		}

		// HTML Floor caps the top list at 5 and puts the rest in one closed disclosure.
		html := renderClarityPage(t, m)
		floor := html[before(html, `<section class="view view-floor"`):before(html, `<section class="view view-cost"`)]
		topStart := before(floor, `<ul class="floor-problems current-only">`)
		topEnd := topStart + before(floor[topStart:], `</ul>`)
		topList := floor[topStart:topEnd]
		if got := strings.Count(topList, `<li class="problem `); got != 5 {
			t.Fatalf("top Floor problem list has %d rows, want 5:\n%s", got, topList)
		}
		moreStart := before(floor, `<details class="floor-problems-more current-only">`)
		if moreStart < 0 {
			t.Fatalf("missing closed more-problems disclosure:\n%s", floor)
		}
		if strings.Contains(floor[moreStart:moreStart+80], " open") {
			t.Fatalf("more-problems disclosure must be closed by default")
		}
		moreEnd := moreStart + before(floor[moreStart:], `</details>`)
		moreBlock := floor[moreStart:moreEnd]
		if !strings.Contains(moreBlock, `<summary>3 more problems</summary>`) {
			t.Fatalf("disclosure summary mismatch:\n%s", moreBlock)
		}
		if got := strings.Count(moreBlock, `<li class="problem `); got != 3 {
			t.Fatalf("more-problems disclosure has %d rows, want 3:\n%s", got, moreBlock)
		}
		// Order across top 5 and disclosure matches Check's severity order.
		at := -1
		for i, want := range []string{
			`problem-door_without_go`,
			`problem-source_failed`,
			`problem-seat_waits_on_dialog`,
			`problem-seat_at_limit`,
			`problem-seat_stalled`,
		} {
			next := strings.Index(topList[at+1:], want)
			if next < 0 {
				t.Fatalf("top list missing %s at slot %d:\n%s", want, i, topList)
			}
			at += next + 1
		}
		for _, want := range []string{`problem-seat_stalled`, `problem-reply_overdue`, `problem-news_overdue`} {
			if !strings.Contains(moreBlock, want) {
				t.Errorf("more-problems disclosure missing %s", want)
			}
		}

		// Exactly 6 problems uses singular "1 more problem".
		m.Asks = nil
		htmlSix := renderClarityPage(t, m)
		if !strings.Contains(htmlSix, `<summary>1 more problem</summary>`) {
			t.Errorf("6 problems should use singular summary '1 more problem'")
		}
	})

	t.Run("FailedSourceRendersOnePlainRowWithDetails", func(t *testing.T) {
		rawErr := "gh pr list --json number,title: HTTP 403 API rate limit exceeded"
		observed := now.Add(-12 * time.Minute)
		m := Model{
			Config:      DefaultConfig(),
			GeneratedAt: now,
			PublishedAt: now.Add(-time.Minute),
			Sources: []SourceView{{
				Name: "github", Status: StatusDegraded, ReadFailed: true,
				ObservedAt: observed, Detail: rawErr,
			}},
		}
		html := renderClarityPage(t, m)
		floor := html[before(html, `<section class="view view-floor"`):before(html, `<section class="view view-cost"`)]
		rowStart := before(floor, `<li class="problem problem-source_failed">`)
		if rowStart < 0 {
			t.Fatalf("missing source_failed problem row")
		}
		rowEnd := rowStart + before(floor[rowStart:], `</li>`)
		row := floor[rowStart:rowEnd]
		detailStart := before(row, `<details class="problem-detail">`)
		if detailStart < 0 {
			t.Fatalf("source_failed row lacks Details disclosure: %s", row)
		}
		face := row[:detailStart]
		details := row[detailStart:]
		if !strings.Contains(face, `<span class="problem-kind">Source failed</span> GitHub could not be read, 12 min ago`) {
			t.Fatalf("source_failed plain row mismatch: %s", face)
		}
		if strings.Contains(face, rawErr) || strings.Contains(face, observed.Format(time.RFC3339)) {
			t.Fatalf("raw command or timestamp leaked onto plain row face: %s", face)
		}
		if !strings.Contains(details, rawErr) || !strings.Contains(details, observed.Format(time.RFC3339)) {
			t.Fatalf("Details disclosure missing raw command or timestamp: %s", details)
		}
	})

	t.Run("NotMeasuredSetupNotePrintsOnceAbovePlates", func(t *testing.T) {
		codexWhy := "No session of this seat was found in the folders the board reads. Add the folder under usage.homes.codex in the user board file. Read mail 1 d ago."
		piWhy := "The session this seat recorded is not among the sessions the board read. If its harness keeps sessions in another folder, add that folder under usage.homes.pi in the user board file. Started 2 h ago, no work seen yet."
		offWhyText := "Usage reading is off. Read mail 10 min ago."
		m := Model{
			Config:      DefaultConfig(),
			GeneratedAt: now,
			PublishedAt: now.Add(-time.Minute),
			Stations: []Station{
				{Session: "s1", Handle: "codex", Harness: "codex", State: StationNotMeasured, StateWhy: codexWhy},
				{Session: "s1", Handle: "builder2", Harness: "pi", State: StationNotMeasured, StateWhy: piWhy},
				{Session: "s1", Handle: "builder5", Harness: "pi", State: StationNotMeasured, StateWhy: piWhy},
				{Session: "s1", Handle: "offseat", Harness: "claude", State: StationNotMeasured, StateWhy: offWhyText},
			},
		}
		html := renderClarityPage(t, m)
		floor := html[before(html, `<section class="view view-floor"`):before(html, `<section class="view view-cost"`)]
		noteAt := before(floor, `<p class="floor-setup-note" id="floor-not-measured-note">`)
		sessionsAt := before(floor, `<div class="floor-sessions">`)
		if noteAt < 0 || sessionsAt < 0 || noteAt > sessionsAt {
			t.Fatalf("setup note must appear once above .floor-sessions (noteAt=%d sessionsAt=%d)", noteAt, sessionsAt)
		}
		if strings.Count(floor, `id="floor-not-measured-note"`) != 1 {
			t.Fatalf("setup note must appear exactly once")
		}
		note := floor[noteAt:sessionsAt]
		if !strings.Contains(note, "usage.homes.codex") || !strings.Contains(note, "usage.homes.pi") {
			t.Fatalf("setup note missing provider config keys: %s", note)
		}
		if got := strings.Count(floor, `<a href="#floor-not-measured-note">Setup note</a>`); got != 3 {
			t.Fatalf("got %d plate links to setup note, want 3", got)
		}
		// Plate faces do not repeat the setup paragraph; side sheets retain it,
		// and a Not measured seat with another reason keeps its own short line.
		for _, handle := range []string{"codex", "builder2", "builder5"} {
			id := stationPlateID("s1", handle)
			start := before(floor, `id="`+id+`"`)
			summaryEnd := start + before(floor[start:], `</summary>`)
			face := floor[start:summaryEnd]
			if strings.Contains(face, "usage.homes.") {
				t.Errorf("plate %s repeated setup paragraph on its face: %s", handle, face)
			}
			if !strings.Contains(face, `<a href="#floor-not-measured-note">Setup note</a>`) {
				t.Errorf("plate %s missing link to setup note: %s", handle, face)
			}
		}
		offID := stationPlateID("s1", "offseat")
		offStart := before(floor, `id="`+offID+`"`)
		offFace := floor[offStart : offStart+before(floor[offStart:], `</summary>`)]
		if !strings.Contains(offFace, offWhyText) || strings.Contains(offFace, "#floor-not-measured-note") {
			t.Errorf("non-setup Not measured seat should keep its own reason: %s", offFace)
		}
	})
}
