package board

import (
	"strings"
	"testing"
	"time"
)

// Field regression, 2026-12-11: one SIGTERM killed every seat wake in
// session1 at 03:05Z and the fleet sat dark for 3.5 hours with no owner
// notice. Check must surface seats whose wake died while they own work,
// aggregating a fleet-wide drop into one problem with the wake-check
// remedy, never an automatic restart.
func TestCheckDeadWakes(t *testing.T) {
	now := time.Date(2026, 12, 11, 6, 40, 0, 0, time.UTC)
	cfg := DefaultConfig()
	deadSeat := func(handle string) Station {
		return Station{
			Session: "s1", Handle: handle, State: StationOff, Counted: true,
			Now:        []string{"one"},
			StartedAt:  now.Add(-4 * time.Hour),
			EvidenceAt: now.Add(-3 * time.Hour),
			StateWhy:   "no wake; last activity 3 h ago",
		}
	}
	model := func(stations ...Station) Model {
		return Model{PublishedAt: now.Add(-time.Minute),
			Stations: stations,
			Columns:  []ColumnView{{ID: "doing", Cards: []Card{{ID: "one", Title: "First card", Stage: StageInProgress}}}}}
	}
	t.Run("fleet-wide drop aggregates into one problem with the wake remedy", func(t *testing.T) {
		problems, err := Check(model(deadSeat("amit2"), deadSeat("amit3"), deadSeat("amit4")), cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		var dead []Problem
		for _, p := range problems {
			if p.Kind == ProblemSeatWakeDead {
				dead = append(dead, p)
			}
		}
		if len(dead) != 1 {
			t.Fatalf("want one aggregated problem, got %+v", dead)
		}
		text := dead[0].Text
		for _, want := range []string{"3 seats", "s1/amit2", "s1/amit3", "s1/amit4", "amq wake check", "agent_safe"} {
			if !strings.Contains(text, want) {
				t.Fatalf("aggregated text missing %q: %s", want, text)
			}
		}
	})
	t.Run("one dead seat names its own wake check", func(t *testing.T) {
		problems, err := Check(model(deadSeat("amit2")), cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		var dead []Problem
		for _, p := range problems {
			if p.Kind == ProblemSeatWakeDead {
				dead = append(dead, p)
			}
		}
		if len(dead) != 1 || dead[0].Handle != "amit2" || dead[0].Session != "s1" {
			t.Fatalf("want one problem for s1/amit2, got %+v", dead)
		}
		if !strings.Contains(dead[0].Text, "amq --session s1 wake check --me amit2 --json") {
			t.Fatalf("missing per-seat remedy: %s", dead[0].Text)
		}
	})
	t.Run("an unread-mail-only dead seat alerts", func(t *testing.T) {
		mailOnly := deadSeat("mailonly")
		mailOnly.Now = nil
		mailOnly.Unread = 3
		problems, err := Check(model(mailOnly), cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		var dead []Problem
		for _, p := range problems {
			if p.Kind == ProblemSeatWakeDead {
				dead = append(dead, p)
			}
		}
		if len(dead) != 1 || dead[0].Handle != "mailonly" {
			t.Fatalf("unread mail with a dead wake must alert, got %+v", problems)
		}
	})
	t.Run("live wake, recent evidence, no work, parked, or fresh start never alarm", func(t *testing.T) {
		live := deadSeat("live")
		live.Wake.Live = true
		recent := deadSeat("recent")
		recent.EvidenceAt = now.Add(-5 * time.Minute)
		idle := deadSeat("idle")
		idle.Now = nil
		parked := deadSeat("parked")
		parked.Wake.Parked = true
		fresh := deadSeat("fresh")
		fresh.StartedAt = now.Add(-2 * time.Minute)
		problems, err := Check(model(live, recent, idle, parked, fresh), cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range problems {
			if p.Kind == ProblemSeatWakeDead {
				t.Fatalf("unexpected dead-wake problem: %+v", p)
			}
		}
	})
	t.Run("a quiet seat with recent evidence is not a dead wake", func(t *testing.T) {
		quiet := deadSeat("quiet")
		quiet.State = StationQuiet
		quiet.EvidenceAt = now.Add(-10 * time.Minute)
		problems, err := Check(model(quiet), cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range problems {
			if p.Kind == ProblemSeatWakeDead {
				t.Fatalf("quiet seat must not read as a dead wake: %+v", p)
			}
		}
	})
}

// One incident identity per affected handle set: a fleet drop notifies
// once, the same dead set never re-notifies, and a new dead set does.
func TestNotifyDeadWakesOneOwnerNotice(t *testing.T) {
	plan, runner := noticeTestPlan(t, noticeStore(t))
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: plan.Session, Handle: reservedHuman, ValidHandle: true})
	at := time.Date(2026, 12, 11, 6, 40, 0, 0, time.UTC)
	plan.Now = func() time.Time { return at }
	deadSeat := func(handle string) Station {
		return Station{Session: plan.Session, Handle: handle, State: StationOff, Counted: true,
			Now: []string{"one"}, StartedAt: at.Add(-4 * time.Hour), EvidenceAt: at.Add(-3 * time.Hour)}
	}
	handles := []string{"amit2", "amit3"}
	plan.Projected = func(_ Snapshot, now time.Time) Model {
		stations := make([]Station, 0, len(handles))
		for _, h := range handles {
			stations = append(stations, deadSeat(h))
		}
		return Model{Schema: Schema, Generation: 1, PublishedAt: now, GeneratedAt: now,
			Stations: stations,
			Columns:  []ColumnView{{ID: "doing", Cards: []Card{{ID: "one", Title: "First card", Stage: StageInProgress}}}}}
	}
	// Two passes over the same fleet drop: exactly one owner notice and
	// one lead notice, then silence.
	for range 2 {
		report := Notify(t.Context(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("notify: %v, %v", report.Err, report.NoticeErr)
		}
	}
	if len(runner.calls) != 2 {
		t.Fatalf("want one lead and one owner notice for the same drop, got %+v", runner.calls)
	}
	recipients := map[string]bool{}
	for _, call := range runner.calls {
		recipients[call.argv[5]] = true
		if !strings.Contains(call.body, "2 seats") || !strings.Contains(call.body, "amq wake check") {
			t.Fatalf("notice body missing fleet drop or remedy: %s", call.body)
		}
	}
	if !recipients["lead"] || !recipients[reservedHuman] {
		t.Fatalf("want lead and owner recipients, got %v", recipients)
	}
	// The drop grows: a new dead set is a new incident and notifies again.
	handles = append(handles, "amit4")
	at = at.Add(time.Hour)
	report := Notify(t.Context(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("notify: %v, %v", report.Err, report.NoticeErr)
	}
	if len(runner.calls) != 4 {
		t.Fatalf("a new dead set must notify again, got %d calls: %+v", len(runner.calls), runner.calls)
	}
}
