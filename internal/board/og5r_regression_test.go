package board

import (
	"context"
	"testing"
	"time"
)

// Repeated passes had pruned the seat-only reservation, then delivered it
// again to the same lead. An open request does not become new with an age
// change; a change of owner/request or a subsequent drain does.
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

	// Active request -> no problem if seat stops being quiet? Explicit healthy
	// drain after reminder makes silence temporarily not alarming, which used
	// to clear all delivery. It must stay reserved without a genuine drain.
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
