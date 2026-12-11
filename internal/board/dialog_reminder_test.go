package board

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// agent-message-queue-ajpf: a marker vanished after its one owner notice,
// leaving the seat with unread work for hours and no incident to recover.
func TestDialogIncidentSurvivesMarkerLossUntilSeatActivity(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	opened := time.Date(2026, time.December, 11, 12, 0, 0, 0, time.UTC)
	input := Input{Now: opened, Results: []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK, ObservedAt: opened,
		AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}},
		Roster: []RosterEntry{{
			Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
			PresenceSource: "notifier_live", LastSentAt: opened.Add(-time.Hour),
			Dialog: &RosterDialog{State: "open", OpenedAt: opened.Format(time.RFC3339), What: "select"},
		}},
	}}}}
	state, err := store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	at := opened.Add(16 * time.Minute)
	plan.Now = func() time.Time { return at }
	plan.Published = &state
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 || runner.calls[1].argv[5] != reservedHuman {
		t.Fatalf("first owner notice: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	firstOwnerCalls := len(runner.calls)

	lost := input
	lost.Results = slices.Clone(input.Results)
	lost.Results[0].Result.Roster = slices.Clone(input.Results[0].Result.Roster)
	lost.Now = opened.Add(17 * time.Minute)
	lost.Results[0].Result.ObservedAt = lost.Now
	lost.Results[0].Result.Roster[0].Dialog = &RosterDialog{State: "none"}
	state, err = store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: lost})
	if err != nil {
		t.Fatal(err)
	}
	plan.Published = &state
	for i, elapsed := range []time.Duration{17 * time.Minute, 76 * time.Minute, 136 * time.Minute, 196 * time.Minute, 256 * time.Minute} {
		at = opened.Add(elapsed)
		report = Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("after %s: err=%v notice=%v", elapsed, report.Err, report.NoticeErr)
		}
		want := firstOwnerCalls + i
		if i > 2 {
			want = firstOwnerCalls + 2
		}
		if len(runner.calls) != want {
			t.Fatalf("after %s: %d notices, want %d", elapsed, len(runner.calls), want)
		}
		if i > 0 && i < 3 && !strings.Contains(runner.calls[len(runner.calls)-1].body, age(elapsed)) {
			t.Fatalf("reminder did not retain dialog age: %q", runner.calls[len(runner.calls)-1].body)
		}
	}
	model := state.Project(DefaultConfig(), at, "test")
	if got := len(model.Inbox.Items); got != 1 {
		t.Fatalf("retained incident Inbox items = %d, want 1", got)
	}
	if got := model.Stations[0].Dialog.State; got != "unconfirmed" {
		t.Fatalf("lost marker became confirmed state %q", got)
	}
	if got := runner.calls[len(runner.calls)-1].body; !strings.Contains(got, "amq wake check --me worker --json --locate-seat") {
		t.Fatalf("owner reminder lacks pane inspection: %q", got)
	}

	beforeRecovery := len(runner.calls)
	for _, tc := range []struct {
		name     string
		activity func(*Acquisition, time.Time)
	}{
		{name: "drain", activity: func(acq *Acquisition, at time.Time) { acq.Input.Results[0].Result.Roster[0].LastReadAt = at }},
		{name: "sent", activity: func(acq *Acquisition, at time.Time) { acq.Input.Results[0].Result.Roster[0].LastSentAt = at }},
		{name: "usage", activity: func(acq *Acquisition, at time.Time) {
			acq.Usage = &UsageView{Accounts: []AccountUsage{{Key: "pi:test", Harness: "pi", Workers: []WorkerUsage{{
				Session: "s1", Handle: "worker", Usage: []Usage{{AsOf: at}},
			}}}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recovered := lost
			recovered.Results = slices.Clone(lost.Results)
			recovered.Results[0].Result.Roster = slices.Clone(lost.Results[0].Result.Roster)
			recovered.Results[0].Result.Roster[0].Dialog = &RosterDialog{State: "none"}
			recovered.Now = opened.Add(257 * time.Minute)
			recovered.Results[0].Result.ObservedAt = recovered.Now
			acq := Acquisition{ProjectID: projectID, Input: recovered}
			tc.activity(&acq, recovered.Now)
			state, err = store.CommitState(context.Background(), acq)
			if err != nil {
				t.Fatal(err)
			}
			if got := state.Input.Results[0].Result.Roster[0].Dialog.State; got != "none" {
				t.Fatalf("new activity retained old marker state %q", got)
			}
			if got := len(state.Project(DefaultConfig(), recovered.Now, "test").Inbox.Items); got != 0 {
				t.Fatalf("new activity left %d Inbox items", got)
			}
			at = recovered.Now
			plan.Published = &state
			report = Notify(context.Background(), plan)
			if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != beforeRecovery {
				t.Fatalf("activity did not close incident: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
			}
			// Restore the retained incident for the next independent activity kind.
			state, err = store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: lost})
			if err != nil {
				t.Fatal(err)
			}
			plan.Published = &state
		})
	}
}
