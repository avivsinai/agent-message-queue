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
			store, projectID := acquisitionTestStore(t)
			input := input
			input.Results = slices.Clone(input.Results)
			input.Results[0].Result.Roster = slices.Clone(input.Results[0].Result.Roster)
			input.Results[0].Result.AMQ = &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}}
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
			if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 {
				t.Fatalf("setup owner notice: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
			}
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
			if got := state.Input.Results[0].Result.Roster[0].Dialog.State; got != "unconfirmed" {
				t.Fatalf("recovery setup has dialog state %q", got)
			}
			if got := len(state.Project(DefaultConfig(), lost.Now, "test").Inbox.Items); got != 1 {
				t.Fatalf("recovery setup has %d Inbox items", got)
			}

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
			if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 {
				t.Fatalf("activity did not close incident: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
			}
		})
	}
}

// agent-message-queue-zdsr: a ledger-only retained incident must not close
// when its marker is absent and the seat has shown no activity.
func TestLedgerDialogIncidentWaitsForObservedActivity(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	opened := time.Date(2026, time.December, 12, 6, 0, 0, 0, time.UTC)
	input := Input{Now: opened, Results: []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK, ObservedAt: opened,
		AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}},
		Roster: []RosterEntry{{
			Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
			PresenceSource: "notifier_live",
			Dialog:         &RosterDialog{State: "open", OpenedAt: opened.Format(time.RFC3339), What: "select"},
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
	plan.Projected = func(s Snapshot, at time.Time) Model {
		return s.ProjectCheck(DefaultConfig(), at, store.Freshness())
	}
	plan.Published = &state
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 {
		t.Fatalf("initial notice: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}

	// A pre-retention snapshot has neither the marker nor an acquisition-time
	// retained copy. The delivered ledger is the only remaining incident fact.
	lost := input
	lost.Results = slices.Clone(input.Results)
	lost.Results[0].Result.Roster = slices.Clone(input.Results[0].Result.Roster)
	lost.Now = opened.Add(2 * time.Hour)
	lost.Results[0].Result.ObservedAt = lost.Now
	lost.Results[0].Result.Roster[0].Dialog = &RosterDialog{State: "none"}
	state, err = store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: lost})
	if err != nil {
		t.Fatal(err)
	}
	at = opened.Add(2 * time.Hour)
	if err := store.WriteFreshness(state, at); err != nil {
		t.Fatal(err)
	}
	plan.Published = &state
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("marker loss: err=%v notice=%v generated=%s published=%s sources=%+v", report.Err, report.NoticeErr, report.Model.GeneratedAt, report.Model.PublishedAt, report.Model.Sources)
	}
	if got := len(report.Model.Inbox.Items); got != 1 {
		t.Fatalf("marker loss without activity left %d Inbox items, want 1", got)
	}
	if got := len(runner.calls); got != 3 {
		t.Fatalf("marker loss without activity sent %d total notices, want 3", got)
	}
	for i := 0; i < 3; i++ {
		at = at.Add(time.Hour)
		if err := store.WriteFreshness(state, at); err != nil {
			t.Fatal(err)
		}
		report = Notify(context.Background(), plan)
	}
	if got := len(runner.calls); got != 4 {
		t.Fatalf("owner reminders were not bounded: %d total notices, want 4", got)
	}

	recovered := lost
	recovered.Results = slices.Clone(lost.Results)
	recovered.Results[0].Result.Roster = slices.Clone(lost.Results[0].Result.Roster)
	recovered.Now = at
	recovered.Results[0].Result.ObservedAt = at
	state, err = store.CommitState(context.Background(), Acquisition{
		ProjectID: projectID,
		Input:     recovered,
		Usage: &UsageView{Accounts: []AccountUsage{{Key: "pi:test", Harness: "pi", Workers: []WorkerUsage{{
			Session: "s1", Handle: "worker", Usage: []Usage{{AsOf: at}},
		}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFreshness(state, at); err != nil {
		t.Fatal(err)
	}
	plan.Published = &state
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 4 {
		t.Fatalf("fresh usage did not close incident: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	if got := len(report.Model.Inbox.Items); got != 0 {
		t.Fatalf("fresh usage left %d Inbox items, want 0", got)
	}
}

// agent-message-queue-zdsr: activity after the marker opened but before its
// loss cannot prove the seat recovered from the prompt.
func TestDialogActivityBeforeMarkerLossDoesNotRecover(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	opened := time.Date(2026, time.December, 12, 6, 0, 0, 0, time.UTC)
	input := Input{Now: opened, Results: []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK, ObservedAt: opened,
		AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}},
		Roster: []RosterEntry{{
			Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
			PresenceSource: "notifier_live", LastSentAt: opened.Add(time.Minute),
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
	plan.Projected = func(s Snapshot, at time.Time) Model {
		return s.ProjectCheck(DefaultConfig(), at, store.Freshness())
	}
	plan.Published = &state
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 {
		t.Fatalf("initial notice: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}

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
	if err := store.WriteFreshness(state, lost.Now); err != nil {
		t.Fatal(err)
	}
	plan.Published = &state
	at = lost.Now
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("marker loss: err=%v notice=%v", report.Err, report.NoticeErr)
	}
	if got := len(report.Model.Inbox.Items); got != 1 {
		t.Fatalf("pre-loss activity closed the incident: %d Inbox items, want 1", got)
	}
	if got := len(runner.calls); got != 2 {
		t.Fatalf("pre-loss activity sent %d total notices before the first reminder, want 2", got)
	}

	recovered := lost
	recovered.Results = slices.Clone(lost.Results)
	recovered.Results[0].Result.Roster = slices.Clone(lost.Results[0].Result.Roster)
	recovered.Now = opened.Add(18 * time.Minute)
	recovered.Results[0].Result.ObservedAt = recovered.Now
	recovered.Results[0].Result.Roster[0].LastReadAt = recovered.Now
	state, err = store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: recovered})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFreshness(state, recovered.Now); err != nil {
		t.Fatal(err)
	}
	plan.Published = &state
	at = recovered.Now
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 {
		t.Fatalf("post-loss activity did not close incident: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	if got := len(report.Model.Inbox.Items); got != 0 {
		t.Fatalf("post-loss activity left %d Inbox items, want 0", got)
	}
}

// Review finding on #2276: an ordinary-loop failure must not cause a second
// owner attempt in the same pass; a later pass still owns the hourly retry.
func TestDialogOwnerFailureDoesNotRetryInSamePass(t *testing.T) {
	opened := time.Date(2026, time.December, 11, 12, 0, 0, 0, time.UTC)
	at := opened.Add(16 * time.Minute)
	store, projectID := acquisitionTestStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead", reservedHuman}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: reservedHuman, ValidHandle: true})
	plan.Now = func() time.Time { return at }
	input := Input{Now: at, Results: []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK, ObservedAt: at,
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
	plan.Published = &state
	runner.failTo = reservedHuman
	report := Notify(context.Background(), plan)
	if len(runner.calls) != 2 {
		t.Fatalf("failed owner delivery retried in one pass: calls=%+v report=%+v", runner.calls, report)
	}
	if report.NoticeErr == nil {
		t.Fatal("failed owner delivery was not reported")
	}
	runner.failTo = ""
	at = at.Add(time.Hour)
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 3 {
		t.Fatalf("later owner reminder did not run once: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}

	// With user in the ordinary recipients, a successful first owner delivery
	// must not suppress the independent hourly schedule on later passes.
	store, projectID = acquisitionTestStore(t)
	plan, runner = noticeTestPlan(t, store)
	plan.Recipients = []string{"lead", reservedHuman}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: reservedHuman, ValidHandle: true})
	at = opened.Add(16 * time.Minute)
	plan.Now = func() time.Time { return at }
	state, err = store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	plan.Published = &state
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 {
		t.Fatalf("initial owner delivery: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
	at = at.Add(time.Hour)
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 3 {
		t.Fatalf("hourly owner reminder after success: calls=%+v err=%v notice=%v", runner.calls, report.Err, report.NoticeErr)
	}
}
