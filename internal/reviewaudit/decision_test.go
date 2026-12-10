package reviewaudit

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func validDecisionContext() map[string]any {
	return map[string]any{
		"event":          DecisionEvent,
		"version":        float64(1),
		"task":           "task-17",
		"reviewed_event": "2026-01-02T03-04-05.006Z_pid123_abcd1234",
		"dispositions": []any{
			map[string]any{"index": float64(0), "disposition": Agree},
			map[string]any{"index": float64(2), "disposition": FalseAlarm},
		},
	}
}

func TestParseDecision(t *testing.T) {
	decision, err := ParseDecision(validDecisionContext())
	if err != nil {
		t.Fatal(err)
	}
	if decision.Task != "task-17" || len(decision.Dispositions) != 2 || decision.Dispositions[1].Index != 2 || decision.Dispositions[1].Disposition != FalseAlarm {
		t.Fatalf("decision = %#v", decision)
	}
}

func TestDecisionRefusesMalformedReferencesAndDuplicates(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"wrong version", func(c map[string]any) { c["version"] = float64(2) }},
		{"missing reviewed event", func(c map[string]any) { delete(c, "reviewed_event") }},
		{"invalid task", func(c map[string]any) { c["task"] = "not a task" }},
		{"empty dispositions", func(c map[string]any) { c["dispositions"] = []any{} }},
		{"negative index", func(c map[string]any) {
			c["dispositions"] = []any{map[string]any{"index": float64(-1), "disposition": Agree}}
		}},
		{"unknown disposition", func(c map[string]any) {
			c["dispositions"] = []any{map[string]any{"index": float64(0), "disposition": "maybe"}}
		}},
		{"duplicate index", func(c map[string]any) {
			c["dispositions"] = []any{map[string]any{"index": float64(0), "disposition": Agree}, map[string]any{"index": float64(0), "disposition": Agree}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			context := validDecisionContext()
			tc.mutate(context)
			if _, err := ParseDecision(context); err == nil {
				t.Fatal("accepted invalid owner decision")
			}
		})
	}
}

func TestDecisionMessageRequiresOwnerAndDecisionKind(t *testing.T) {
	context := validDecisionContext()
	if err := ValidateEnvelope(context, format.KindDecision, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	if err := ValidateEnvelope(context, format.KindDecision, "agent"); err == nil {
		t.Fatal("accepted an agent owner decision")
	}
	if err := ValidateEnvelope(context, format.KindAnswer, thread.HumanHandle); err == nil {
		t.Fatal("accepted a non-decision owner answer")
	}
	context["event"] = "unrelated"
	if err := ValidateEnvelope(context, format.KindStatus, "agent"); err != nil {
		t.Fatalf("unrelated event was changed: %v", err)
	}
}
