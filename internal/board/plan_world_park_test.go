package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/plan"
)

func TestPlanItemsClosedNonVerdictHandoverReleasesBuilder(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	model := Model{
		Columns: []ColumnView{{Cards: []Card{{ID: "work-old", Title: "Handover", Stage: StageInProgress,
			Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "builder"}}}}}},
		Requests: RequestView{Recent: []Request{{
			Message: Message{ID: "review-1", Kind: format.KindReviewRequest, Created: now.Add(-time.Hour).Format(time.RFC3339Nano),
				Context: map[string]any{"task_ref": "work-old", "handoff": map[string]any{"commit": "80ef0901ad9a7ab0ac288422437bb300270e846f"}}},
			Sender: &Participant{Session: "s1", Handle: "builder"}, Open: false, ObligationState: ObligationClosed,
			Recipients: []RequestRecipient{{Session: "s1", Handle: "reviewer", Scoped: true, DirectReplies: []string{"status-1"}}},
		}}},
	}
	activity := TaskActivityReport{Active: []ActiveTaskActivity{{CardID: "work-old", Stage: "doing",
		Owners: []TaskOwner{{Kind: "agent", Session: "s1", Handle: "builder"}}}}}
	seats := []plan.Seat{{Host: "host", Session: "s1", Handle: "builder"}, {Host: "host", Session: "s1", Handle: "reviewer"}}
	items, _ := planItems(Snapshot{HostID: "host"}, model, activity, seats, now)
	if len(items) != 1 || items[0].Stage != plan.Review || len(items[0].Working) != 0 || len(items[0].Asked) != 1 || items[0].Asked[0] != "host/s1/reviewer" {
		t.Fatalf("closed handover projection = %+v", items)
	}
}

func TestApplyPlanParkStatesProjectsActiveWaitOnly(t *testing.T) {
	started := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	parked, resumed, rework := "agent-message-queue-p1", "agent-message-queue-p2", "agent-message-queue-p3"
	world := plan.World{Items: []plan.Item{
		{ID: parked, Stage: plan.Building},
		{ID: resumed, Stage: plan.Building},
		{ID: rework, Stage: plan.Rework},
	}}
	event := func(id, item, reason string, startedAt time.Time, endedAt time.Time) Message {
		context := map[string]any{
			"event": format.DispatchParkEvent, "task": item, "reason": reason,
			"started_at": startedAt.Format(time.RFC3339Nano),
		}
		if !endedAt.IsZero() {
			context["ended_at"] = endedAt.Format(time.RFC3339Nano)
		}
		return Message{ID: id, Thread: format.DispatchThreadID(item), From: "builder", To: []string{"builder"},
			Kind: format.KindStatus, Labels: []string{"task:" + item}, Context: context, Created: startedAt.Format(time.RFC3339Nano)}
	}
	snapshot := Snapshot{Messages: map[string]Message{
		"parked":   event("park-1", parked, "owner decision", started, time.Time{}),
		"resume-0": event("park-2", resumed, "outside deploy", started, time.Time{}),
		"resume-1": event("resume-2", resumed, "outside deploy", started, started.Add(time.Hour)),
		"rework":   event("park-3", rework, "stale wait", started, time.Time{}),
	}}
	applyPlanParkStates(world, snapshot)
	if got := world.Items[0]; !got.Parked || got.Stage != plan.Parked || !got.ParkedSince.Equal(started) || got.ParkedReason != "owner decision" {
		t.Fatalf("active park projection = %+v", got)
	}
	if got := world.Items[1]; got.Parked || got.Stage != plan.Building || got.ParkedReason != "" {
		t.Fatalf("resumed projection = %+v", got)
	}
	if got := world.Items[2]; got.Parked || got.Stage != plan.Rework {
		t.Fatalf("rework must stay held = %+v", got)
	}
}
