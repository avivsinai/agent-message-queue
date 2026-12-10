package board

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestProjectFreshnessStampConfirmsWithoutChangingMeasurements(t *testing.T) {
	ctx := context.Background()
	store := noticeStore(t)
	measuredAt := time.Date(2026, time.November, 29, 10, 0, 0, 0, time.UTC)
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	input := Input{Now: measuredAt, Results: []NamedResult{
		{Name: "claude-tasks", Result: Result{Status: StatusOK, ObservedAt: measuredAt, Items: []Item{{Ref: Ref{Kind: "claude-task", ID: "task"}, Namespace: "list", Title: "A live task", State: StateActive, Structural: true, UpdatedAt: measuredAt.Add(-time.Hour)}}, NativeScopes: map[string]NativeScope{"list": {Complete: true}}}},
		{Name: "amq", Result: Result{Status: StatusDegraded, ReadFailed: true, ObservedAt: measuredAt}},
	}}
	state, err := store.CommitState(ctx, Acquisition{ProjectID: initial.ProjectID, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	state.PublishedAt = measuredAt
	freshAt := measuredAt.Add(15 * time.Second)
	if err = store.WriteFreshness(state, freshAt); err != nil {
		t.Fatal(err)
	}
	fresh := state.ProjectFresh(state.Input.Config, freshAt, "", store.Freshness())
	found := false
	for _, task := range fresh.Catalogue {
		for _, fact := range task.Facts {
			if fact.Alias == "claude-tasks:list:task" {
				found = true
				if !fact.ObservedAt.Equal(measuredAt) {
					t.Errorf("source fact observed_at=%s, want measurement %s", fact.ObservedAt, measuredAt)
				}
			}
		}
	}
	if !found {
		t.Fatalf("successful source fact was dropped: %+v", fresh.Catalogue)
	}
	if !fresh.PublishedAt.Equal(state.PublishedAt) || !fresh.ConfirmedAt.Equal(freshAt) || fresh.Stale {
		t.Fatalf("distinct measurement and confirmation: %+v", fresh)
	}
	for _, source := range fresh.Sources {
		want := measuredAt
		if !source.ObservedAt.Equal(want) {
			t.Errorf("%s freshness %s, want %s", source.Name, source.ObservedAt, want)
		}
	}
}

// The Floor evaluates the same unchanged publication against its current
// clock; it is not gated to a journal or snapshot change.
func TestNotifyUnchangedPublicationUsesCurrentClock(t *testing.T) {
	store := noticeStore(t)
	plan, calls := noticeTestPlan(t, store)
	start := time.Date(2026, time.November, 29, 10, 0, 0, 0, time.UTC)
	amq := Result{Status: StatusOK, ObservedAt: start, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: store.BaseRoot}}}, Roster: []RosterEntry{
		{Session: "s1", Handle: "lead", ValidHandle: true, Counted: true, UnreadCount: 1, OldestUnreadAgeSeconds: 301, EligibleCount: 1, OldestEligibleUnreadAgeSeconds: 301, LastReadAt: start.Add(-time.Hour), PresenceSource: "notifier_live"},
		{Session: "s1", Handle: "floor", ValidHandle: true, Counted: true},
	}}
	initial, err := store.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	state, err := store.CommitState(context.Background(), Acquisition{ProjectID: initial.ProjectID, Input: Input{Config: plan.Config, Now: start, Results: []NamedResult{{Name: "amq", Result: amq}}}})
	if err != nil {
		t.Fatal(err)
	}
	state.PublishedAt = start
	plan.Published = &state
	plan.Now = func() time.Time { return start.Add(31 * time.Minute) }
	if err := store.WriteFreshness(state, plan.Now()); err != nil {
		t.Fatal(err)
	}
	report := Notify(context.Background(), plan)
	if report.Err != nil {
		t.Fatal(report.Err)
	}
	if len(report.Problems) != 1 || report.Problems[0].Kind != ProblemSeatStalled || len(calls.calls) != 3 {
		t.Fatalf("unchanged generation missed the crossed deadline: %+v; sends=%d", report, len(calls.calls))
	}
	for _, call := range calls.calls {
		if !strings.Contains(call.body, "unread mail waits") {
			t.Errorf("deadline notice body %q", call.body)
		}
	}
}
