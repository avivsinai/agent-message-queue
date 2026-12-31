package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Regression for znod6: the delivery belongs to the latest assignee,
// so model evidence before that assignment must not join the delivery.
func TestDeliveryModelStartsAtLatestAssignment(t *testing.T) {
	state, created := modelHistoryFixture(t)
	state.ModelUses = usage.ModelUses{
		"alpha/alpha-2": {modelUse(created, "other-work", "model-old", 2, 10, false)},
	}
	modelHistoryEvent(t, &state, created, "dispatch", "alpha", "alpha-lead", format.KindTodo, 0, map[string]any{"task_ref": "t-model"})
	dispatch := state.Messages[state.BaseRoot+"#dispatch"]
	dispatch.Thread, dispatch.To = format.DispatchThreadID("t-model"), []string{"alpha-1"}
	state.Messages[dispatch.Key] = dispatch
	modelHistoryEvent(t, &state, created, "move", "alpha", "alpha-lead", format.KindTodo, 20, map[string]any{"task_ref": "t-model", "predecessor": "dispatch"})
	move := state.Messages[state.BaseRoot+"#move"]
	move.Thread, move.To = format.DispatchThreadID("t-model"), []string{"alpha-2"}
	state.Messages[move.Key] = move
	modelHistoryEvent(t, &state, created, "delivery", "alpha", "alpha-2", "handoff", 30,
		modelHistoryDelivery("t-model", strings.Repeat("a", 40), "S"), "task:t-model")

	rows := state.deliveryHistory(created, created.Add(time.Hour), created.Add(time.Hour)).Rows
	if len(rows) != 1 || rows[0].Seat != "alpha-2" {
		t.Fatalf("delivery attribution = %+v", rows)
	}
	if rows[0].Model != "" {
		t.Fatalf("reassigned task used model %q from before the assignee received it: %+v", rows[0].Model, rows[0])
	}
}

// Regression for znod6: a landing actor's session must not replace the
// session of the reviewer named by its typed review event.
func TestReviewerModelUsesDirectResponseSession(t *testing.T) {
	state, created := modelHistoryFixture(t)
	state.ModelUses = usage.ModelUses{
		"one/reviewer": {modelUse(created, "old", "model-old", 20, 26, false)},
		"two/reviewer": {modelUse(created, "new", "model-new", 20, 25, false)},
	}
	modelHistoryEvent(t, &state, created, "request", "two", "builder", format.KindReviewRequest, 20, map[string]any{"task_ref": "t-model"})
	request := state.Messages[state.BaseRoot+"#request"]
	request.Thread, request.To = "review/t-model", []string{"reviewer"}
	state.Messages[request.Key] = request
	modelHistoryEvent(t, &state, created, "response", "two", "reviewer", format.KindReviewResponse, 25,
		modelHistoryReview("t-model", "pass", 1, false), "task:t-model")
	response := state.Messages[state.BaseRoot+"#response"]
	response.Thread, response.Refs = request.Thread, []string{"request"}
	state.Messages[response.Key] = response
	landingReview := modelHistoryReview("t-model", "pass", 1, false)
	landingReview["reviewer"] = "reviewer"
	modelHistoryEvent(t, &state, created, "landing-review", "one", "merger", "event", 26, landingReview, "task:t-model")
	modelHistoryEvent(t, &state, created, "delivery", "one", "builder", "handoff", 24,
		modelHistoryDelivery("t-model", strings.Repeat("a", 40), "S"), "task:t-model")

	rows := state.deliveryHistory(created, created.Add(time.Hour), created.Add(time.Hour)).Rows
	if len(rows) != 1 || rows[0].Review == nil {
		t.Fatalf("delivery review = %+v", rows)
	}
	if got := rows[0].Review.ReviewerModel; got != "model-new" {
		t.Fatalf("reviewer in session two used model-new, landing record produced %q: %+v", got, rows[0].Review)
	}
}
