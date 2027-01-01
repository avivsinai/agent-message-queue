package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestRetroDeliveryStartedAtStaysInBeadsNamespace(t *testing.T) {
	since := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	startedAt := since.Add(time.Hour)
	assignedAt := startedAt.Add(15 * time.Minute)
	deliveredAt := since.Add(2 * time.Hour)
	state := Snapshot{
		HistoryBaseline: since,
		Input:           Input{Results: []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK}}}},
		Messages:        map[string]Message{},
		Facts: map[string]AliasFact{"fact-a": {Fact: Item{
			Namespace: "namespace-a", Ref: Ref{Kind: RefBead, ID: "shared-1"},
			Evidence: []Evidence{{Field: "started_at", Value: startedAt.Format(time.RFC3339Nano), At: startedAt}},
		}}},
	}
	for _, namespace := range []string{"namespace-a", "namespace-b"} {
		if namespace == "namespace-b" {
			state.Messages["assignment-b"] = Message{
				Namespace: namespace, Root: "/" + namespace, Key: "assignment-b", ID: "assignment-b",
				Kind: format.KindTodo, Thread: format.DispatchThreadID("shared-1"), Session: "session-" + namespace,
				From: "lead", To: []string{"worker"}, Created: assignedAt.Format(time.RFC3339Nano),
				Context: map[string]any{"task_ref": "shared-1"},
			}
		}
		id := "delivery-" + namespace
		state.Messages[id] = Message{
			Namespace: namespace, Root: "/" + namespace, Key: id, ID: id,
			Kind: "status", Thread: format.DispatchThreadID("shared-1"), Session: "session-" + namespace,
			From: "worker", Created: deliveredAt.Format(time.RFC3339Nano),
			Labels:  []string{"done", "task:shared-1"},
			Context: map[string]any{"event": "delivered", "task": "shared-1", "sha": strings.Repeat("a", 40), "size": "S"},
		}
	}

	// Review on #3171 head 580c2d0d: a delivery in namespace B must not use
	// namespace A's Beads start for the same task ID.
	report := state.deliveryHistory(since, since.Add(24*time.Hour), since.Add(24*time.Hour))
	if len(report.Rows) != 2 {
		t.Fatalf("rows = %+v", report.Rows)
	}
	for _, row := range report.Rows {
		if row.Session == "session-namespace-a" {
			assertRetroDeliveryTime(t, "namespace A start", row.StartedAt, startedAt)
			if row.StartSource != "recorded" {
				t.Fatalf("namespace A start source = %q", row.StartSource)
			}
		} else {
			assertRetroDeliveryTime(t, "namespace B start", row.StartedAt, assignedAt)
			if row.StartSource != "assigned" {
				t.Fatalf("namespace B did not use its own assignment: %+v", row)
			}
		}
	}
}
