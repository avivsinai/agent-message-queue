package board

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Issue #3232: a dead-wake notice gave an external chat only the terminal
// remedy. Review found that a new chat can have a different default session.
// A base mailbox cannot be joined at all.
func TestDeadWakeOffersClaudeJoinOnlyForExternalHandles(t *testing.T) {
	project := t.TempDir()
	base := filepath.Join(project, ".agent-mail")
	if err := os.MkdirAll(filepath.Join(base, "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	decl := `{"schema":1,"default_session":"work","agents":[{"handle":"claude","command":["claude"]}],"external":["mayor"]}`
	if err := os.WriteFile(filepath.Join(project, ".amq", "launch.json"), []byte(decl), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 11, 6, 40, 0, 0, time.UTC)
	cfg := DefaultConfig()
	for _, tc := range []struct{ handle, session string }{
		{"claude", "work"}, {"mayor", "work"}, {"claude", ""}, {"mayor", ""},
	} {
		handle := tc.handle
		s := Snapshot{BaseRoot: base, Generation: 1, PublishedAt: now}
		s.Input.Results = []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now,
			AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: tc.session}}},
			Roster: []RosterEntry{{Session: tc.session, Handle: handle, ValidHandle: true, Counted: true, UnreadCount: 1}},
		}}}
		problems, err := Check(s.ProjectCheck(cfg, now, Freshness{}), cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		var notice string
		for _, p := range problems {
			if p.Kind == ProblemSeatWakeDead && p.Handle == handle {
				notice = p.Text
			}
		}
		if !strings.Contains(notice, wakeCheckCommand(tc.session, handle)) {
			t.Fatalf("%s: missing wake check in %+v", handle, problems)
		}
		hints := []string{"Claude Code", "amq coop install-hooks", "new session", "amq coop join --me mayor --session work"}
		if tc.session == "" {
			if strings.Contains(notice, "amq coop join") {
				t.Fatalf("cannot join a base mailbox: %s", notice)
			}
			hints = []string{"Claude Code", "the operator", "named session", "amq wake check --me mayor --session <name>"}
		}
		for _, hint := range hints {
			if strings.Contains(notice, hint) != (handle == "mayor") {
				t.Fatalf("%s: unexpected guidance for %q: %s", handle, hint, notice)
			}
		}
	}
}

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
		if dead[0].Session != "s1" {
			t.Fatalf("aggregated problem must carry its session, got %q", dead[0].Session)
		}
		text := dead[0].Text
		for _, want := range []string{"3 seats", "amit2", "amit3", "amit4", "amq --session s1 wake check", "agent_safe"} {
			if !strings.Contains(text, want) {
				t.Fatalf("aggregated text missing %q: %s", want, text)
			}
		}
	})
	t.Run("dead seats in different sessions never aggregate together", func(t *testing.T) {
		other := deadSeat("other1")
		other.Session = "s2"
		problems, err := Check(model(deadSeat("amit2"), deadSeat("amit3"), other), cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		var dead []Problem
		for _, p := range problems {
			if p.Kind == ProblemSeatWakeDead {
				dead = append(dead, p)
			}
		}
		if len(dead) != 2 {
			t.Fatalf("want one problem per session, got %+v", dead)
		}
		bySession := map[string]Problem{}
		for _, p := range dead {
			bySession[p.Session] = p
		}
		if bySession["s1"].Handle != "amit2,amit3" || bySession["s2"].Handle != "other1" {
			t.Fatalf("session scoping wrong: %+v", dead)
		}
	})
	t.Run("a silenced dead seat keeps one notice carrying the wake remedy", func(t *testing.T) {
		// A real dead seat with open asks past liveness also raises
		// seat_silent_on_work. The silence notice must carry the wake
		// remedy, not mask it: silence guidance alone never says the seat
		// cannot drain until its wake is restored.
		m := model(deadSeat("amit2"))
		m.openWork = []openWorkAsk{{
			root: "/base", Key: "/base#req-1", Kind: "todo", Subject: "Ship it",
			Owner:  Participant{Session: "s1", Handle: "amit2"},
			Opened: now.Add(-3 * time.Hour),
		}}
		problems, err := Check(m, cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		var silent *Problem
		deadCount := 0
		for i := range problems {
			switch problems[i].Kind {
			case ProblemSeatSilentOnWork:
				silent = &problems[i]
			case ProblemSeatWakeDead:
				deadCount++
			}
		}
		if silent == nil {
			t.Fatalf("expected the silence problem, got %+v", problems)
		}
		if deadCount != 0 {
			t.Fatalf("silenced seat must not get a second problem: %+v", problems)
		}
		if !strings.Contains(silent.Text, "wake is dead") || !strings.Contains(silent.Text, "amq --session s1 wake check --me amit2 --json") {
			t.Fatalf("silence notice must carry the wake remedy: %s", silent.Text)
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
	t.Run("a managed running seat without a doorbell alerts immediately", func(t *testing.T) {
		seat := deadSeat("managed")
		seat.Now = nil
		seat.Unread = 0
		seat.EvidenceAt = now
		seat.StartedAt = now
		seat.Doorbell = &SeatDoorbell{State: "no_wake", Reason: "no wake lock"}
		problems, err := Check(model(seat), cfg, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range problems {
			if p.Kind == ProblemSeatWakeDead && p.Handle == "managed" && strings.Contains(p.Text, "it is running") {
				return
			}
		}
		t.Fatalf("proven no_wake must alert without work, unread mail, or age: %+v", problems)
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
		if !strings.Contains(call.body, "2 seats") || !strings.Contains(call.body, "wake check") {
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

// A base-session (empty Session) wake incident must deliver once from the
// base observer, never from a named session's notifier: with the ordinary
// seat routing an empty session matched every observer and each one sent
// its own lead and owner copy.
func TestNotifyDeadWakeBaseSessionDeliversOnlyFromBaseObserver(t *testing.T) {
	at := time.Date(2026, 12, 11, 6, 40, 0, 0, time.UTC)
	baseModel := func() Model {
		return Model{Schema: Schema, Generation: 1, PublishedAt: at, GeneratedAt: at,
			Stations: []Station{{
				Session: "", Handle: "builder", State: StationOff, Counted: true,
				Now: []string{"one"}, StartedAt: at.Add(-4 * time.Hour), EvidenceAt: at.Add(-3 * time.Hour),
			}},
			Columns: []ColumnView{{ID: "doing", Cards: []Card{{ID: "one", Title: "First card", Stage: StageInProgress}}}}}
	}
	t.Run("base observer delivers", func(t *testing.T) {
		plan, runner := noticeTestPlan(t, noticeStore(t))
		plan.Session = ""
		plan.Recipients = []string{"lead"}
		plan.Roster = []RosterEntry{
			{Session: "", Handle: "floor", ValidHandle: true},
			{Session: "", Handle: "lead", ValidHandle: true},
			{Session: "", Handle: reservedHuman, ValidHandle: true},
		}
		plan.Now = func() time.Time { return at }
		plan.Projected = func(_ Snapshot, _ time.Time) Model { return baseModel() }
		report := Notify(t.Context(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("notify: %v, %v", report.Err, report.NoticeErr)
		}
		if len(runner.calls) != 2 {
			t.Fatalf("base observer must deliver lead and owner copies, got %+v", runner.calls)
		}
	})
	t.Run("named session observer stays silent on the base incident", func(t *testing.T) {
		plan, runner := noticeTestPlan(t, noticeStore(t))
		plan.Session = "s1"
		plan.Recipients = []string{"lead"}
		plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: reservedHuman, ValidHandle: true})
		plan.Now = func() time.Time { return at }
		plan.Projected = func(_ Snapshot, _ time.Time) Model { return baseModel() }
		report := Notify(t.Context(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("notify: %v, %v", report.Err, report.NoticeErr)
		}
		for _, call := range runner.calls {
			if strings.Contains(call.body, "lost its wake") {
				t.Fatalf("named session must not deliver the base wake incident: %+v", call)
			}
		}
	})
}
