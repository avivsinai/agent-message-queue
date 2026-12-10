package board

import (
	"context"
	"strings"
	"testing"
	"time"
)

// agent-message-queue-ylp8: seven multi-day-old silent-seat records buried
// one current incident. Dormancy bounds active display only; Check retains
// every known obligation and its owner-only withdrawal command.
func TestDormantProblemsStayInCheckWithoutFloodingActiveView(t *testing.T) {
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	ask := requestMessage("old", "todo", "p2p/user__builder", "user", []string{"builder"}, "s1", old)
	ask.Created = old.Format(time.RFC3339Nano)
	second := requestMessage("older", "review_request", "p2p/user__builder", "user", []string{"builder"}, "s1", old.Add(-time.Hour))
	snapshot := requestSnapshot(ask, second)
	snapshot.Input.Results = []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Project: "proj", Sessions: []SessionInfo{{Name: "s1", Path: "/base/s1"}}}, Roster: []RosterEntry{{
		Session: "s1", Handle: "builder", ValidHandle: true, Counted: true, LastReadAt: old,
	}}}}}
	m := snapshot.ProjectCheck(DefaultConfig(), now, Freshness{})
	m.Generation = 1
	m.PublishedAt = now
	m.Stations = append(m.Stations, Station{Session: "s1", Handle: "current", State: StationStalled, Counted: true, LastActivity: now.Add(-time.Hour), Wake: StationWake{Live: true}})
	m.Sources = []SourceView{{Name: "amq", Status: StatusOK}, {Name: "usage", Status: StatusOK}}
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	byKind := func(rows []Problem, kind ProblemKind) []Problem {
		var out []Problem
		for _, p := range rows {
			if p.Kind == kind {
				out = append(out, p)
			}
		}
		return out
	}
	if len(problems) != 3 || len(byKind(problems, ProblemSeatSilentOnWork)) != 2 || len(byKind(problems, ProblemSeatStalled)) != 1 {
		t.Fatalf("full check = %+v", problems)
	}
	silents := byKind(problems, ProblemSeatSilentOnWork)
	seenRequests := map[string]bool{}
	for _, silent := range silents {
		seenRequests[silent.Request] = true
		if !strings.Contains(silent.Text, "withdraw (owner): amq thread settle --me user --requester user --thread p2p/user__builder --owed-by builder") {
			t.Fatalf("owner-only drill-down remedy missing: %q", silent.Text)
		}
	}
	if !seenRequests["/base#old"] || !seenRequests["/base#older"] {
		t.Fatalf("full check omitted an obligation: %+v", silents)
	}
	active := activeProblems(m, problems, now)
	if len(active) != 2 || len(byKind(active, ProblemSeatStalled)) != 1 {
		t.Fatalf("active problems = %+v", active)
	}
	summary := byKind(active, ProblemSeatSilentOnWork)[0]
	if summary.Handle != "" || !strings.Contains(summary.Text, "2 dormant silent-work alert") || !strings.Contains(summary.Text, "amq-board check --json") {
		t.Fatalf("dormant summary = %+v", summary)
	}

	// Live or recently active seats never become dormant merely because an
	// obligation is old. Partial activity reads also fail closed.
	for name, mutate := range map[string]func(*Model){
		"live wake":       func(m *Model) { m.Stations[0].Wake.Live = true },
		"recent activity": func(m *Model) { m.Stations[0].LastActivity = now.Add(-time.Hour) },
		"partial AMQ":     func(m *Model) { m.Sources[0].Partial = true },
		"partial usage":   func(m *Model) { m.Sources[1].Partial = true },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := m
			candidate.Stations = append([]Station(nil), m.Stations...)
			candidate.Sources = append([]SourceView(nil), m.Sources...)
			mutate(&candidate)
			if got := activeProblems(candidate, problems, now); len(got) != 3 || len(byKind(got, ProblemSeatSilentOnWork)) != 2 || byKind(got, ProblemSeatSilentOnWork)[0].Handle != "builder" {
				t.Fatalf("active problems = %+v", got)
			}
		})
	}

	t.Run("live sibling of handle-only obligation", func(t *testing.T) {
		candidate := m
		candidate.Stations = append([]Station(nil), m.Stations...)
		candidate.Stations[0].Session = ""
		sibling := candidate.Stations[0]
		sibling.Session = "s2"
		sibling.Wake.Live = true
		candidate.Stations = append(candidate.Stations, sibling)
		handleOnly := append([]Problem(nil), problems...)
		for i := range handleOnly {
			if handleOnly[i].Kind == ProblemSeatSilentOnWork {
				handleOnly[i].Session = ""
			}
		}
		if got := activeProblems(candidate, handleOnly, now); len(byKind(got, ProblemSeatSilentOnWork)) != 2 {
			t.Fatalf("live sibling was hidden: %+v", got)
		}
	})
}

// agent-message-queue-ylp8: a multi-day unconfirmed marker must not mask a
// current dialog, while a confirmed state=open prompt always remains active.
func TestDormantUnconfirmedDialogDoesNotHideConfirmedPrompt(t *testing.T) {
	now := time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	m := Model{PublishedAt: now, GeneratedAt: now, Sources: []SourceView{{Name: "amq", Status: StatusOK}}}
	m.Stations = []Station{
		{Session: "s1", Handle: "old", LastActivity: old, Dialog: &SeatDialog{State: "unconfirmed", OpenedAt: old}},
		{Session: "s1", Handle: "confirmed", LastActivity: old, Dialog: &SeatDialog{State: "open", OpenedAt: old}},
	}
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 2 {
		t.Fatalf("check = %+v", problems)
	}
	active := activeProblems(m, problems, now)
	if len(active) != 1 || active[0].Handle != "confirmed" {
		t.Fatalf("active dialog problems = %+v", active)
	}
}

// agent-message-queue-ylp8: dormant grouping suppresses repeated delivery
// without deleting the incident's delivery history or its open obligation.
func TestNotifyDoesNotSendDormantSilentRequest(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 10, 2, 19, 0, 0, time.UTC)
	old := now.Add(-72 * time.Hour)
	model := Model{
		PublishedAt: now, GeneratedAt: now,
		Sources:  []SourceView{{Name: "amq", Status: StatusOK}, {Name: "usage", Status: StatusOK}},
		Stations: []Station{{Session: "s1", Handle: "builder", Counted: true, State: StationOff, LastActivity: old, EvidenceAt: old, lastReadAt: old}},
		openWork: []openWorkAsk{{Key: "old-request", Kind: "todo", Subject: "old request", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: old}},
	}
	incident := silentRequestIncident("s1", "old-request", "builder")
	pair := plan.deliveredPair(incident, "lead")
	if err := store.writeDelivered(map[deliveredEntry]time.Time{pair: old}); err != nil {
		t.Fatal(err)
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model { model.PublishedAt, model.GeneratedAt = at, at; return model }
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 0 {
		t.Fatalf("dormant notification: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	if len(report.Problems) != 1 || report.Problems[0].Request != "old-request" {
		t.Fatalf("full check lost dormant obligation: %+v", report.Problems)
	}
	delivered, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := delivered[pair]; !ok {
		t.Fatalf("dormant pass pruned delivery history: %+v", delivered)
	}
}
