package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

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
	// The owner removed the Mail tab, which showed the cutoff. The page now
	// shows it where an open question passed it: the older obligations line.
	question := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", now.Add(-3*time.Hour))
	state := requestSnapshot(question)
	html := renderClarityPage(t, state.Project(cfg, now, "audit"))
	if !strings.Contains(html, `open before the 1 h 30 min obligation window`) {
		t.Error("the page rounds the configured 90m cutoff")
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
	if strings.Count(cost, limit) != 1 || !strings.Contains(cost, `<div class="usage-limit-text">`+limit+`</div>`) {
		t.Error("the same account limit must print only in the Limits table")
	}
	if !strings.Contains(cost, "other sessions (1):") || !strings.Contains(cost, "Fixture account coverage note") {
		t.Error("other-session usage and its note remain under fleet usage")
	}
}

// Health puts a prompt for the owner first, caps the other visible problems at
// five in Check's severity order, keeps machine text and check uncapped, folds failed-source
// command/timestamps into Details; machine Floor retains measurement reasons.
func TestHealthProblemCapSeverityAndFloorText(t *testing.T) {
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

		// Health puts the prompt for the owner first, caps the other rows of
		// the top list at 5 and puts the rest in one closed disclosure.
		html := renderClarityPage(t, m)
		floor := viewHTML(t, html, `<section class="view view-status"`)
		topStart := before(floor, `<ul class="health-problems status-problems"`)
		topEnd := topStart + before(floor[topStart:], `</ul>`)
		topList := floor[topStart:topEnd]
		if got := strings.Count(topList, `<li class="status-row problem `); got != 6 {
			t.Fatalf("top Health problem list has %d rows, want the prompt and 5 more:\n%s", got, topList)
		}
		// The class and the id let the page keep it open on a live update.
		moreStart := before(floor, `<details class="health-more item-details" id="health-more">`)
		if moreStart < 0 {
			t.Fatalf("missing closed more-problems disclosure:\n%s", floor)
		}
		if strings.Contains(floor[moreStart:moreStart+80], " open") {
			t.Fatalf("more-problems disclosure must be closed by default")
		}
		moreEnd := moreStart + before(floor[moreStart:], `</details>`)
		moreBlock := floor[moreStart:moreEnd]
		if !strings.Contains(moreBlock, `<summary>2 more problems</summary>`) {
			t.Fatalf("disclosure summary mismatch:\n%s", moreBlock)
		}
		if got := strings.Count(moreBlock, `<li class="status-row problem `); got != 2 {
			t.Fatalf("more-problems disclosure has %d rows, want 2:\n%s", got, moreBlock)
		}
		// After the prompt, the order across the top list and the disclosure
		// matches Check's severity order.
		at := -1
		for i, want := range []string{
			`problem-seat_waits_on_dialog`,
			`problem-door_without_go`,
			`problem-source_failed`,
			`problem-seat_at_limit`,
			`problem-seat_stalled`,
			`problem-seat_stalled`,
		} {
			next := strings.Index(topList[at+1:], want)
			if next < 0 {
				t.Fatalf("top list missing %s at slot %d:\n%s", want, i, topList)
			}
			at += next + 1
		}
		for _, want := range []string{`problem-reply_overdue`, `problem-news_overdue`} {
			if !strings.Contains(moreBlock, want) {
				t.Errorf("more-problems disclosure missing %s", want)
			}
		}

		// The prompt and exactly 6 other problems use singular "1 more problem".
		m.Asks = m.Asks[:1]
		htmlSeven := renderClarityPage(t, m)
		if !strings.Contains(htmlSeven, `<summary>1 more problem</summary>`) {
			t.Errorf("the prompt and 6 other problems should use singular summary '1 more problem'")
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
		floor := viewHTML(t, html, `<section class="view view-status"`)
		rowStart := before(floor, `<li class="status-row problem problem-source_failed">`)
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
		if !strings.Contains(face, `<b class="problem-kind">Source failed</b> GitHub could not be read, 12 min ago`) {
			t.Fatalf("source_failed plain row mismatch: %s", face)
		}
		if strings.Contains(face, rawErr) || strings.Contains(face, observed.Format(time.RFC3339)) {
			t.Fatalf("raw command or timestamp leaked onto plain row face: %s", face)
		}
		// The check time is readable on every part of the page, never an ISO
		// stamp. The reader's raw error stays in the text face, off the page.
		if strings.Contains(details, rawErr) || !strings.Contains(details, "Checked "+clockWords(observed)+".") {
			t.Fatalf("Details disclosure shows the raw error or lacks the readable check time: %s", details)
		}
		if strings.Contains(details, observed.Format(time.RFC3339)) {
			t.Fatalf("Details disclosure shows an ISO time stamp: %s", details)
		}
	})

	t.Run("MachineFloorRetainsMeasurementReasons", func(t *testing.T) {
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
				{Session: "s1", Handle: "offseat", Harness: "claude", State: StationNotMeasured, StateWhy: offWhyText},
			},
		}
		var text strings.Builder
		writeFloor(&text, m, now, false)
		for _, want := range []string{"usage.homes.codex", "usage.homes.pi", offWhyText} {
			if !strings.Contains(text.String(), want) {
				t.Errorf("machine Floor lost measurement reason %q", want)
			}
		}
	})
}
