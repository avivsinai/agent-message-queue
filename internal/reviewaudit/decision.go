// Package reviewaudit parses owner decisions about immutable review findings.
package reviewaudit

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	// DecisionEvent identifies an owner decision on one reviewed task event.
	DecisionEvent = "review_disposition"
	Agree         = "agree"
	FalseAlarm    = "false_alarm"
	NotWorthIt    = "not_worth_it"
)

// Disposition names one zero-based finding in the referenced reviewed event.
type Disposition struct {
	Index       int    `json:"index"`
	Disposition string `json:"disposition"`
}

// Decision is the validated flat context of an owner review disposition.
type Decision struct {
	Task          string        `json:"task"`
	ReviewedEvent string        `json:"reviewed_event"`
	Dispositions  []Disposition `json:"dispositions"`
}

// ValidateEnvelope admits this decision only on the owner's explicit decision
// message. Board-side proof still checks the immutable owner outbox record.
func ValidateEnvelope(context map[string]any, kind, from string) error {
	if context["event"] != DecisionEvent {
		return nil
	}
	if from != thread.HumanHandle {
		return fmt.Errorf("context.event %q requires the owner sender", DecisionEvent)
	}
	if kind != format.KindDecision {
		return fmt.Errorf("context.event %q requires --kind %s", DecisionEvent, format.KindDecision)
	}
	_, err := ParseDecision(context)
	return err
}

// ParseDecision validates schema 1 without consulting the reviewed event.
// Finding existence is checked by the reader against that immutable event.
func ParseDecision(context map[string]any) (Decision, error) {
	decision := Decision{Dispositions: []Disposition{}}
	if event, _ := context["event"].(string); event != DecisionEvent {
		return decision, fmt.Errorf("context.event: want %q", DecisionEvent)
	}
	if version, ok := context["version"].(float64); !ok || version != 1 {
		return decision, fmt.Errorf("context.version: want 1")
	}
	task, ok := context["task"].(string)
	if !ok {
		return decision, fmt.Errorf("context.task: want a task id")
	}
	if _, _, err := format.ParseTaskRef(map[string]any{format.TaskRefKey: task}); err != nil {
		return decision, fmt.Errorf("context.task: %w", err)
	}
	decision.Task = task
	reviewedEvent, ok := context["reviewed_event"].(string)
	if !ok || fsq.ValidateMessageFilename(reviewedEvent+".md") != nil {
		return decision, fmt.Errorf("context.reviewed_event: want a message id")
	}
	decision.ReviewedEvent = reviewedEvent
	dispositions, ok := context["dispositions"].([]any)
	if !ok || len(dispositions) == 0 {
		return decision, fmt.Errorf("context.dispositions: want a non-empty list")
	}
	seen := map[int]bool{}
	for i, raw := range dispositions {
		item, ok := raw.(map[string]any)
		if !ok {
			return decision, fmt.Errorf("context.dispositions[%d]: want an object", i)
		}
		value, ok := item["index"].(float64)
		if !ok || value < 0 || value != float64(int(value)) {
			return decision, fmt.Errorf("context.dispositions[%d].index: want a non-negative integer", i)
		}
		index := int(value)
		if seen[index] {
			return decision, fmt.Errorf("context.dispositions[%d].index: duplicate finding index %d", i, index)
		}
		seen[index] = true
		valueName, ok := item["disposition"].(string)
		if !ok || (valueName != Agree && valueName != FalseAlarm && valueName != NotWorthIt) {
			return decision, fmt.Errorf("context.dispositions[%d].disposition: want agree, false_alarm, or not_worth_it", i)
		}
		decision.Dispositions = append(decision.Dispositions, Disposition{Index: index, Disposition: valueName})
	}
	return decision, nil
}
