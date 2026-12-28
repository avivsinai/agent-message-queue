package board

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// stallFixture publishes, through the production commit path, seats whose
// last activity was at slept and whose one actionable message arrived 30
// seconds later. At now, with no activity since, every seat reads stalled.
func stallFixture(t *testing.T, handles []string, slept, now time.Time) (NotifyPlan, *noticeRunner) {
	t.Helper()
	plan, runner := noticeTestPlan(t, noticeStore(t))
	plan.Recipients = []string{"lead"}
	var roster []RosterEntry
	for _, handle := range handles {
		roster = append(roster, RosterEntry{Session: "s1", Handle: handle, ValidHandle: true, Counted: true, PresenceSource: "notifier_live", UnreadCount: 1, EligibleCount: 1, OldestUnreadAt: slept.Add(30 * time.Second), OldestEligibleUnreadAt: slept.Add(30 * time.Second), LastReadAt: slept})
	}
	initial, err := plan.Store.ReadPublication(t.Context(), Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	state, err := plan.Store.CommitState(t.Context(), Acquisition{ProjectID: initial.ProjectID, Input: Input{Now: now, Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: plan.Store.BaseRoot}}}, Roster: roster}}}}})
	if err != nil {
		t.Fatal(err)
	}
	plan.Published = &state
	return plan, runner
}

func stallPass(t *testing.T, plan NotifyPlan, runner *noticeRunner, at time.Time, afterGap bool, kind ProblemKind) (sent []string) {
	t.Helper()
	before := len(runner.calls)
	plan.Now = func() time.Time { return at }
	plan.AfterServiceGap = afterGap
	report := Notify(t.Context(), plan)
	if report.Err != nil || report.NoticeErr != nil {
		t.Fatalf("pass at %s: err=%v notice=%v", at.Format(time.RFC3339), report.Err, report.NoticeErr)
	}
	if !slices.ContainsFunc(report.Problems, func(p Problem) bool { return p.Kind == kind }) {
		t.Fatalf("pass at %s: no %s problem in %+v", at.Format(time.RFC3339), kind, report.Problems)
	}
	for _, call := range runner.calls[before:] {
		sent = append(sent, strings.Join(call.argv, " "))
	}
	return sent
}

// A laptop that slept longer than the liveness window woke to a "seat
// stalled" or "fleet stalled" notice on the first floor pass, although every
// seat was fine: the seats had simply not run during the sleep. The first
// pass after a service gap now holds both notices; a seat that is still
// stalled on the next pass is reported then.
func TestStallNoticeWaitsOnePassAfterServiceGap(t *testing.T) {
	slept := time.Date(2026, time.December, 28, 9, 0, 0, 0, time.UTC)
	woke := slept.Add(2 * time.Hour)
	for _, tc := range []struct {
		name    string
		handles []string
		kind    ProblemKind
	}{
		{"one seat", []string{"builder"}, ProblemSeatStalled},
		{"most seats", []string{"builder", "lead-seat", "reviewer"}, ProblemFleetStalled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, runner := stallFixture(t, tc.handles, slept, woke)
			if sent := stallPass(t, plan, runner, woke, true, tc.kind); len(sent) != 0 {
				t.Fatalf("first pass after the gap sent %d notices: %v", len(sent), sent)
			}
			sent := stallPass(t, plan, runner, woke.Add(time.Minute), false, tc.kind)
			if len(sent) != 1 || !strings.Contains(sent[0], string(tc.kind)) {
				t.Fatalf("next pass with the seats still stalled sent %v, want one %s notice", sent, tc.kind)
			}
		})
	}
}

// Without a gap, a stalled seat is reported on the first pass.
func TestStallNoticeFirstPassWithoutGap(t *testing.T) {
	slept := time.Date(2026, time.December, 28, 9, 0, 0, 0, time.UTC)
	now := slept.Add(2 * time.Hour)
	plan, runner := stallFixture(t, []string{"builder"}, slept, now)
	sent := stallPass(t, plan, runner, now, false, ProblemSeatStalled)
	if len(sent) != 1 || !strings.Contains(sent[0], string(ProblemSeatStalled)) {
		t.Fatalf("first pass without a gap sent %v, want one %s notice", sent, ProblemSeatStalled)
	}
}

// A shared model error is one the seats recorded themselves, not one inferred
// from elapsed time: its fleet notice is sent on the first pass after a gap.
func TestModelErrorFleetNoticeDoesNotWaitAfterServiceGap(t *testing.T) {
	const requestError = "400 invalid request: unknown model"
	for _, tc := range []struct {
		name    string
		message string
		failing []string
		cause   string
	}{
		{name: "connection error", message: outageUnreachable, failing: []string{"builder", "reviewer"}, cause: modelOutageCause},
		{name: "same request error", message: requestError, failing: []string{"builder", "reviewer", "tester"}, cause: "model:" + normalizedModelError(requestError)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOutageFloor(t, "builder", "reviewer", "tester")
			for _, seat := range tc.failing {
				f.fail(seat, tc.message)
			}
			f.plan.AfterServiceGap = true
			problems, notices := f.pass(time.Minute)
			shared := slices.ContainsFunc(problems, func(p Problem) bool { return p.Kind == ProblemFleetStalled && p.CardID == tc.cause })
			if !shared || len(notices) != 1 || !strings.Contains(notices[0], string(ProblemFleetStalled)) {
				t.Fatalf("first pass after the gap: problems = %+v, notices = %q, want one %s notice for %q", problems, notices, ProblemFleetStalled, tc.cause)
			}
		})
	}
}
