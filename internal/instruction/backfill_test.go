package instruction

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Review finding: a history name at the locked recheck must change the plan.
func TestBackfillRechecksHistoryNamesUnderLock(t *testing.T) {
	fixture := newImportFixture(t)
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	first := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "first-native",
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: "p2p/user__user",
		Created: created.Format(time.RFC3339Nano), Kind: format.KindTodo}, Body: "first\n"}
	writeLifecycleMessage(t, fixture.root, first)
	preview, err := Backfill(fixture.root, "")
	if err != nil {
		t.Fatal(err)
	}
	late := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "late-native",
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: "p2p/user__user",
		Created: created.Add(time.Second).Format(time.RFC3339Nano), Kind: format.KindTodo}, Body: "late\n"}
	backfillLockedRecheckHook = func() {
		backfillLockedRecheckHook = nil
		writeLifecycleMessage(t, fixture.root, late)
	}
	defer func() { backfillLockedRecheckHook = nil }()
	if _, err := Backfill(fixture.root, preview.PlanSHA256); displayid.ErrorReason(err) != "plan_changed" {
		t.Fatalf("late history name confirmation = %v", err)
	}
}
