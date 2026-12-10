package board

import (
	"context"
	"testing"
	"time"
)

// Repeated passes had pruned the seat-only reservation, then delivered it
// again to the same lead. An open request does not become new with an age
// change; a change of owner/request or a subsequent drain does.
func TestNotifySeatSilentOnWorkUpgradeKeepsLegacyRequestNotice(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 10, 2, 19, 0, 0, time.UTC)
	old := deliveredEntry{Incident: `["seat_silent_on_work","s1","builder"]`, To: "builder", Session: "s1"}
	lead := old
	lead.To = "lead"
	sent := now.Add(-plan.Config.ReadyGrace)
	if err := store.writeDelivered(map[deliveredEntry]time.Time{old: sent, lead: sent}); err != nil {
		t.Fatal(err)
	}
	model := Model{
		Stations: []Station{{Session: "s1", Handle: "builder", Counted: true, State: StationQuiet, EvidenceAt: now.Add(-48 * time.Minute), lastReadAt: now.Add(-48 * time.Minute), Wake: StationWake{Live: true}}},
		openWork: []openWorkAsk{{Key: "upgrade-request", Kind: "todo", Subject: "keep first notice", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: now.Add(-48 * time.Minute)}},
	}
	model.GeneratedAt, model.PublishedAt = now, now
	plan.Projected = func(_ Snapshot, at time.Time) Model { return model }
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 0 {
		t.Fatalf("legacy request replayed on upgrade: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	delivered, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	incident := silentRequestIncident("s1", "upgrade-request", "builder")
	if _, migrated := delivered[plan.deliveredPair(incident, "builder")]; !migrated {
		t.Fatalf("legacy reservation did not migrate: %+v", delivered)
	}
}

func TestNotifySeatSilentOnWorkSettlementAndCrossSessionPrune(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	now := time.Date(2026, time.December, 10, 2, 19, 0, 0, time.UTC)
	foreign := deliveredEntry{Incident: silentRequestIncident("s2", "pending", "owner"), To: "lead", Session: "s2"}
	current := deliveredEntry{Incident: silentRequestIncident("s1", "resolved", "builder"), To: "lead", Session: "s1"}
	if err := store.writeDelivered(map[deliveredEntry]time.Time{foreign: now.Add(-time.Hour), current: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	model := Model{GeneratedAt: now, PublishedAt: now}
	plan.Projected = func(_ Snapshot, at time.Time) Model { return model }
	plan.Now = func() time.Time { return now }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 0 {
		t.Fatalf("healthy settled pass: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	delivered, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := delivered[foreign]; !exists {
		t.Fatal("local pruning deleted a different session's notice")
	}
	if _, exists := delivered[current]; exists {
		t.Fatal("settled request remained retained without observed drain")
	}
}

func TestNotifySeatSilentOnWorkDoesNotRepeatOpenRequest(t *testing.T) {
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	start := time.Date(2026, time.December, 9, 22, 40, 0, 0, time.UTC)
	builder := Station{
		Session: "s1", Handle: "builder", Counted: true, State: StationQuiet,
		EvidenceAt: start.Add(-48 * time.Minute), lastReadAt: start.Add(-48 * time.Minute), Wake: StationWake{Live: true},
	}
	model := Model{
		Stations: []Station{builder},
		openWork: []openWorkAsk{{Key: "original-8-day-request", Kind: "todo", Subject: "finish this request", Owner: Participant{Session: "s1", Handle: "builder"}, Opened: start.Add(-48 * time.Minute)}},
	}
	plan.Projected = func(_ Snapshot, at time.Time) Model {
		model.GeneratedAt, model.PublishedAt = at, at
		return model
	}
	plan.Now = func() time.Time { return start }
	for pass := 0; pass < 2; pass++ {
		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil || len(report.Problems) != 1 {
			t.Fatalf("initial notice pass %d: %+v err=%v notice=%v", pass+1, report.Problems, report.Err, report.NoticeErr)
		}
	}
	if len(runner.calls) != 1 || runner.calls[0].argv[5] != "builder" {
		t.Fatalf("first notice sent = %+v", runner.calls)
	}
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + time.Hour) }
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 || runner.calls[1].argv[5] != "lead" {
		t.Fatalf("lead was notified more than once or did not receive first escalation: %+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}

	// Healthy busy pass: usage/another turn suppresses the quiet-seat symptom,
	// but no drain occurred and the original request did not change. Ordinary
	// pruning must not replay it when the same seat becomes quiet again.
	model.Stations[0].State = StationWorking
	model.Stations[0].EvidenceAt = start.Add(plan.Config.ReadyGrace + 90*time.Minute)
	plan.Now = func() time.Time { return model.Stations[0].EvidenceAt }
	report = Notify(context.Background(), plan)
	if len(report.Problems) != 0 || report.Err != nil || len(runner.calls) != 2 {
		t.Fatalf("healthy busy pass: calls=%d problems=%+v err=%v", len(runner.calls), report.Problems, report.Err)
	}
	model.Stations[0] = builder
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + 100*time.Minute) }
	Notify(context.Background(), plan)
	if len(runner.calls) != 2 {
		t.Fatalf("repeat after temporarily working on another turn: %+v", runner.calls)
	}

	model.Stations = nil
	model.Sources = []SourceView{{Name: "amq", ReadFailed: true}}
	report = Notify(context.Background(), plan)
	if len(runner.calls) != 3 || report.Problems[0].Kind != ProblemSourceFailed {
		t.Fatalf("degraded source pass did not preserve fixture: calls=%d problems=%+v", len(runner.calls), report.Problems)
	}
	model.Stations = []Station{builder}
	model.Sources = nil
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + 2*time.Hour) }
	Notify(context.Background(), plan)
	if len(runner.calls) != 3 {
		t.Fatalf("same unchanged request repeated its lead notice after a source gap: %+v", runner.calls)
	}

	// A drain later than this request's notice deliberately re-arms the next
	// genuine silent observation. It is not a successful completion claim.
	model.Stations[0].lastReadAt = start.Add(plan.Config.ReadyGrace + 3*time.Hour)
	model.Stations[0].EvidenceAt = model.Stations[0].lastReadAt
	plan.Now = func() time.Time { return model.Stations[0].EvidenceAt }
	Notify(context.Background(), plan)
	if len(runner.calls) != 3 {
		t.Fatal("a drain must clear only itself")
	}
	model.Stations[0] = builder
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + 4*time.Hour) }
	Notify(context.Background(), plan)
	if len(runner.calls) != 4 || runner.calls[3].argv[5] != "builder" {
		t.Fatalf("a real seat drain should re-arm the request: %+v", runner.calls)
	}

	// Request identity distinguishes a new ask on one seat.
	model.openWork[0].Key = "new-assignment-request"
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + 5*time.Hour) }
	Notify(context.Background(), plan)
	if len(runner.calls) != 5 || runner.calls[4].argv[5] != "builder" {
		t.Fatalf("a changed request should retain its own first notice: %+v", runner.calls)
	}

	// Owner change on the same request is a different obligation, not an
	// unsolicited repeated reminder to the previous owner's lead.
	model.openWork[0].Owner.Handle = "builder2"
	model.Stations[0].Handle = "builder2"
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder2", ValidHandle: true})
	plan.Now = func() time.Time { return start.Add(plan.Config.ReadyGrace + 6*time.Hour) }
	Notify(context.Background(), plan)
	if len(runner.calls) != 6 || runner.calls[5].argv[5] != "builder2" {
		t.Fatalf("owner change should re-arm only the new owner: %+v", runner.calls)
	}
}
