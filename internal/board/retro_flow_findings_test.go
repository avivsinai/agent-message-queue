package board

import (
	"testing"
	"time"
)

func TestRetroFlowPostDeliveryFindingsSeparateKnownZeroFromUnknown(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	message := func(id, task string, minute int, event string, labels ...string) Message {
		return Message{ID: id, Namespace: "repo", Created: base.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339Nano),
			Labels: append([]string{"task:" + task}, labels...), Context: map[string]any{"event": event, "task": task}}
	}
	state := Snapshot{Messages: map[string]Message{}}
	for _, task := range []string{"origin-after", "origin-before"} {
		state.Messages["d-"+task] = message("d-"+task, task, 10, "delivered")
		reviewMinute := 20
		if task == "origin-before" {
			reviewMinute = 1
		}
		review := message("r-"+task, task, reviewMinute, "reviewed")
		review.Context["verdict"] = "pass"
		review.Context["round"] = float64(1)
		state.Messages["r-"+task] = review
	}
	state.Messages["fix-after"] = message("fix-after", "fix-after", 30, "delivered", "fix-of:origin-after")
	state.Messages["fix-before"] = message("fix-before", "fix-before", 5, "delivered", "fix-of:origin-before")
	state.Messages["fix-unknown"] = message("fix-unknown", "fix-unknown", 30, "delivered", "fix-of:missing-origin")
	got := state.retroFlowPostDeliveryFindings(base, base.Add(time.Hour))
	if got.Count != 1 || got.Unknown != 1 || got.Total != 3 {
		t.Fatalf("findings = %+v, want one after delivery, one known before delivery, one unknown", got)
	}
}
