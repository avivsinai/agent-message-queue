package boardcontract

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestReduceReviewHandoverMalformedRequest(t *testing.T) {
	const commit = "80ef0901ad9a7ab0ac288422437bb300270e846f"
	item := "work-old"
	entries := []thread.Entry{
		{ID: "assign", Kind: format.KindTodo, Thread: format.DispatchThreadID(item), Context: map[string]any{"task_ref": item}},
		{ID: "valid", Kind: format.KindReviewRequest, From: "seat", To: []string{"other"}, Context: map[string]any{"task_ref": item, "handoff": map[string]any{"commit": commit}}},
		{ID: "malformed", Kind: format.KindReviewRequest, From: "seat", To: []string{"other"}, Context: map[string]any{"task_ref": item, "handoff": map[string]any{"commit": "not-a-commit"}}},
	}
	t.Run("newer malformed request fails closed", func(t *testing.T) {
		state := ReduceReviewHandover(entries, item)
		if !state.Invalid || state.HandedOver {
			t.Fatalf("malformed newer handoff released builder: %+v", state)
		}
	})
	t.Run("later valid request recovers", func(t *testing.T) {
		recovered := append(append([]thread.Entry(nil), entries...), thread.Entry{ID: "recovered", Kind: format.KindReviewRequest, From: "seat", To: []string{"lead"}, Context: map[string]any{"task_ref": item, "handoff": map[string]any{"commit": commit}}})
		state := ReduceReviewHandover(recovered, item)
		if state.Invalid || !state.HandedOver || state.RequestID != "recovered" {
			t.Fatalf("later valid request did not recover: %+v", state)
		}
	})
}
