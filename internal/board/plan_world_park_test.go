package board

import (
	"slices"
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
	snapshot := Snapshot{HostID: "host", Messages: map[string]Message{"review-1": model.Requests.Recent[0].Message}}
	items, _ := planItems(snapshot, &taskActivityPlan{model: model}, activity, seats, now)
	if len(items) != 1 || items[0].Stage != plan.Review || len(items[0].Working) != 0 || len(items[0].Asked) != 1 || items[0].Asked[0] != "host/s1/reviewer" {
		t.Fatalf("closed handover projection = %+v", items)
	}
}

func TestPlanItemsHandoverUsesAssignmentAndRepairEvidence(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name  string
		later Message
	}{
		{name: "newer assignment", later: Message{ID: "assign-2", Kind: format.KindTodo, Thread: format.DispatchThreadID("work-old"),
			Context: map[string]any{"task_ref": "work-old"}, Created: now.Format(time.RFC3339Nano)}},
		{name: "repair verdict", later: Message{ID: "response-2", Kind: format.KindReviewResponse, From: "reviewer", Refs: []string{"review-1"},
			Context: map[string]any{"review_verdict": map[string]any{"verdict": "changes_requested", "commit": "80ef0901ad9a7ab0ac288422437bb300270e846f"}}, Created: now.Format(time.RFC3339Nano)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := Message{ID: "review-1", Kind: format.KindReviewRequest, From: "builder", To: []string{"reviewer"}, Created: now.Add(-time.Hour).Format(time.RFC3339Nano),
				Context: map[string]any{"task_ref": "work-old", "handoff": map[string]any{"commit": "80ef0901ad9a7ab0ac288422437bb300270e846f"}}}
			model := Model{
				Columns: []ColumnView{{Cards: []Card{{ID: "work-old", Title: "Handover", Stage: StageInProgress,
					Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "builder"}}}}}},
				Requests: RequestView{Recent: []Request{{Message: request, Sender: &Participant{Session: "s1", Handle: "builder"}, Open: false, ObligationState: ObligationClosed,
					Recipients: []RequestRecipient{{Session: "s1", Handle: "reviewer", Scoped: true}}}}},
			}
			activity := TaskActivityReport{Active: []ActiveTaskActivity{{CardID: "work-old", Stage: "doing",
				Owners: []TaskOwner{{Kind: "agent", Session: "s1", Handle: "builder"}}}}}
			seats := []plan.Seat{{Host: "host", Session: "s1", Handle: "builder"}, {Host: "host", Session: "s1", Handle: "reviewer"}}
			snapshot := Snapshot{HostID: "host", Messages: map[string]Message{"review-1": request, "later-2": test.later}}
			items, _ := planItems(snapshot, &taskActivityPlan{model: model}, activity, seats, now)
			if len(items) != 1 || items[0].Stage != plan.Building || len(items[0].Asked) != 0 {
				t.Fatalf("handover should be held = %+v", items)
			}
		})
	}
}

func TestPlanItemsHandoverIncludesAllCurrentHeadReaders(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	newFixture := func() (Model, Snapshot) {
		review := func(id, reviewer string, created time.Time) Message {
			return Message{ID: id, Thread: "work/thread", From: "builder", To: []string{reviewer},
				Kind: format.KindReviewRequest, Created: created.Format(time.RFC3339Nano),
				Context: map[string]any{"task_ref": "work-old", "handoff": map[string]any{"commit": "80ef0901ad9a7ab0ac288422437bb300270e846f", "reviewer": reviewer}}}
		}
		first, second := review("review-other", "other", now.Add(time.Minute)), review("review-lead", "lead", now.Add(2*time.Minute))
		model := Model{
			Columns: []ColumnView{{Cards: []Card{{ID: "work-old", Title: "Handover", Stage: StageInProgress,
				Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "builder"}}}}}},
			Requests: RequestView{Recent: []Request{
				{Message: first, Sender: &Participant{Session: "s1", Handle: "builder"}, Recipients: []RequestRecipient{{Handle: "other", Session: "s1", Scoped: true}}, ObligationState: ObligationClosed},
				{Message: second, Sender: &Participant{Session: "s1", Handle: "builder"}, Recipients: []RequestRecipient{{Handle: "lead", Session: "s1", Scoped: true}}, Open: true, ObligationState: ObligationOpen},
			}},
		}
		snapshot := Snapshot{HostID: "host", Messages: map[string]Message{
			"assignment": {ID: "assignment", Thread: format.DispatchThreadID("work-old"), Kind: format.KindTodo, From: "builder", To: []string{"builder"}, Created: now.Format(time.RFC3339Nano), Context: map[string]any{"task_ref": "work-old"}},
			first.ID:     first,
			second.ID:    second,
		}}
		return model, snapshot
	}
	activity := TaskActivityReport{Active: []ActiveTaskActivity{{CardID: "work-old", Stage: "doing",
		Owners: []TaskOwner{{Kind: "agent", Session: "s1", Handle: "builder"}}}}}
	seats := []plan.Seat{{Host: "host", Session: "s1", Handle: "builder"}, {Host: "host", Session: "s1", Handle: "other"}, {Host: "host", Session: "s1", Handle: "lead"}}

	t.Run("all readers remain reviewers", func(t *testing.T) {
		model, snapshot := newFixture()
		items, _ := planItems(snapshot, &taskActivityPlan{model: model}, activity, seats, now)
		if len(items) != 1 || items[0].Stage != plan.Review || !slices.Contains(items[0].Asked, "host/s1/other") || !slices.Contains(items[0].Asked, "host/s1/lead") {
			t.Fatalf("item = %+v, want Review with both current-head readers", items)
		}
	})

	t.Run("one reader repair suppresses the other open review", func(t *testing.T) {
		model, snapshot := newFixture()
		model.Requests.Recent[0].Recipients[0].Verdict = &ReviewVerdict{Verdict: "changes_requested", Commit: "80ef0901ad9a7ab0ac288422437bb300270e846f"}
		model.openWork = []openWorkAsk{{Key: "review-lead", Kind: format.KindReviewRequest, BeadID: "work-old", Owner: Participant{Session: "s1", Handle: "lead"}, Opened: now.Add(2 * time.Minute)}}
		snapshot.Messages["repair"] = Message{ID: "repair", Thread: "work/thread", From: "other", To: []string{"builder"}, Kind: format.KindReviewResponse, Created: now.Add(3 * time.Minute).Format(time.RFC3339Nano), Refs: []string{"review-other"},
			Context: map[string]any{"review_verdict": map[string]any{"verdict": "changes_requested", "commit": "80ef0901ad9a7ab0ac288422437bb300270e846f"}}}
		items, _ := planItems(snapshot, &taskActivityPlan{model: model}, activity, seats, now)
		if len(items) != 1 || items[0].Stage != plan.Building || len(items[0].Asked) != 0 {
			t.Fatalf("item = %+v, want Building with the repair obligation", items)
		}
	})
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

func TestApplyPlanParkStatesEndsWaitOnReassignment(t *testing.T) {
	started := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	item := "agent-message-queue-p4"
	world := plan.World{Items: []plan.Item{{ID: item, Stage: plan.Building}}}
	snapshot := Snapshot{Messages: map[string]Message{
		"park": {ID: "park", Thread: format.DispatchThreadID(item), Kind: format.KindStatus, Labels: []string{"task:" + item},
			Context: map[string]any{"event": format.DispatchParkEvent, "task": item, "reason": "owner", "started_at": started.Format(time.RFC3339Nano)}, Created: started.Format(time.RFC3339Nano)},
		"assign": {ID: "assign", Thread: format.DispatchThreadID(item), Kind: format.KindTodo,
			Context: map[string]any{"task_ref": item}, Created: started.Add(time.Hour).Format(time.RFC3339Nano)},
	}}
	applyPlanParkStates(world, snapshot)
	if got := world.Items[0]; got.Parked || got.Stage != plan.Building {
		t.Fatalf("reassignment retained former holder park = %+v", got)
	}
}

func TestApplyPlanParkStatesPreservesNonBuildingStages(t *testing.T) {
	started := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	world := plan.World{Items: []plan.Item{
		{ID: "agent-message-queue-p5", Stage: plan.Review},
		{ID: "agent-message-queue-p6", Stage: plan.Merge},
		{ID: "agent-message-queue-p7", Stage: plan.Owner},
		{ID: "agent-message-queue-p8", Stage: plan.Rework},
	}}
	snapshot := Snapshot{Messages: map[string]Message{}}
	for _, item := range world.Items {
		snapshot.Messages[item.ID] = Message{ID: "park-" + item.ID, Thread: format.DispatchThreadID(item.ID), Kind: format.KindStatus, Labels: []string{"task:" + item.ID},
			Context: map[string]any{"event": format.DispatchParkEvent, "task": item.ID, "reason": "owner", "started_at": started.Format(time.RFC3339Nano)}, Created: started.Format(time.RFC3339Nano)}
	}
	applyPlanParkStates(world, snapshot)
	for _, item := range world.Items {
		if item.Parked || item.Stage == plan.Parked {
			t.Fatalf("non-Building item became parked = %+v", item)
		}
	}
}
