package board

import (
	"context"
	"strings"
	"testing"
	"time"
)

// agent-message-queue-iwri: on 2026-12-11 at 03:05Z one SIGTERM ended every
// session1 seat wake; the fleet sat dark for 3.5 h with no owner notice
// because an Off station produced no Check problem at all.
func TestFleetDark(t *testing.T) {
	now := time.Date(2026, 12, 11, 6, 40, 0, 0, time.UTC)
	old := now.Add(-4 * time.Hour)
	offSeat := func(handle string) Station {
		return Station{
			Session: "s1", Handle: handle, Counted: true,
			State: StationOff, StateWhy: "No wake. Nothing seen in the last liveness window.",
			Now: []string{"card-" + handle}, LastActivity: old, EvidenceAt: old,
		}
	}
	m := Model{
		PublishedAt: now,
		Stations: []Station{
			offSeat("builder1"), offSeat("builder2"), offSeat("builder3"),
			{Session: "s2", Handle: "elsewhere", Counted: true, State: StationOff, Now: []string{"x"}, LastActivity: old, EvidenceAt: old},
			{Session: "s1", Handle: "live", Counted: true, State: StationWorking, Wake: StationWake{Live: true}},
			// An Off seat with no work and no mail is ordinary churn and never
			// counts toward the fleet event.
			{Session: "s1", Handle: "idle", Counted: true, State: StationOff, LastActivity: old, EvidenceAt: old},
		},
	}
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	var dark []Problem
	for _, p := range problems {
		if p.Kind == ProblemFleetDark {
			dark = append(dark, p)
		}
	}
	if len(dark) != 1 {
		t.Fatalf("fleet_dark problems = %+v; want exactly one", problems)
	}
	p := dark[0]
	if p.Session != "s1" || p.CardID != "builder1, builder2, builder3" {
		t.Fatalf("fleet_dark identity = session %q seats %q", p.Session, p.CardID)
	}
	for _, want := range []string{"builder1", "builder2", "builder3", "amq wake check"} {
		if !strings.Contains(p.Text, want) {
			t.Fatalf("fleet_dark text misses %q: %s", want, p.Text)
		}
	}
	if strings.Contains(p.Text, "elsewhere") || strings.Contains(p.Text, "idle") {
		t.Fatalf("fleet_dark text names a seat outside the event: %s", p.Text)
	}
	if p.Incident() == "" {
		t.Fatal("fleet_dark has no incident identity")
	}

	// One Off seat with work is churn, not a fleet event.
	m.Stations = []Station{offSeat("builder1")}
	problems, err = Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		if p.Kind == ProblemFleetDark {
			t.Fatalf("a single Off seat raised fleet_dark: %+v", p)
		}
	}

	// Live wakes suppress the event even when every other fact looks dark.
	m.Stations = []Station{offSeat("builder1"), offSeat("builder2")}
	for i := range m.Stations {
		m.Stations[i].Wake.Live = true
	}
	problems, err = Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		if p.Kind == ProblemFleetDark {
			t.Fatalf("live wakes raised fleet_dark: %+v", p)
		}
	}
}

// The fleet-dark notice goes to the owner exactly once, deduplicated across
// passes: the dead seats cannot read mail, so per-seat delivery is pointless.
func TestFleetDarkNotifiesOwnerOnce(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: reservedHuman, ValidHandle: true})
	now := time.Now().UTC()
	old := now.Add(-4 * time.Hour)
	model := Model{Schema: Schema, Generation: 1, GeneratedAt: now, PublishedAt: now,
		Sources: []SourceView{{Name: "amq", Status: StatusOK, ObservedAt: now}},
		Stations: []Station{
			{Session: "s1", Handle: "builder1", Counted: true, State: StationOff, Now: []string{"a"}, LastActivity: old, EvidenceAt: old},
			{Session: "s1", Handle: "builder2", Counted: true, State: StationOff, Now: []string{"b"}, LastActivity: old, EvidenceAt: old},
		},
	}
	plan.Projected = func(_ Snapshot, _ time.Time) Model { return model }
	for range 2 {
		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("notify: %v, %v", report.Err, report.NoticeErr)
		}
	}
	if len(runner.calls) != 1 || runner.calls[0].argv[5] != reservedHuman {
		t.Fatalf("want exactly one notice to the owner, got %+v", runner.calls)
	}
	if !strings.Contains(runner.calls[0].body, "builder1") || !strings.Contains(runner.calls[0].body, "builder2") {
		t.Fatalf("notice body misses a dark seat: %q", runner.calls[0].body)
	}
}
