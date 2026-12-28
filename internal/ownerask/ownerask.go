// Package ownerask holds the owner's side of open requests: the facts of one
// opener that the board and amq both show.
package ownerask

import (
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Decision is the one reader of a message's decision block, used by the
// board's item options, decided rows and answer resolution, and by amq owner
// list: a stale page cannot answer a message that is no longer valid. ok is
// false, and why names the reason in one short sentence, when the stored fact
// says the raw context repeated a key, the block does not parse, the task_ref
// is malformed, or the block disagrees with its message's envelope.
func Decision(m thread.Entry) (d format.Decision, ok bool, why string) {
	if m.ContextError != "" {
		return format.Decision{}, false, "the message's context repeats the key " + m.ContextError
	}
	d, present, err := format.ParseDecision(m.Context)
	if err != nil {
		return format.Decision{}, false, err.Error()
	}
	if !present {
		return format.Decision{}, false, ""
	}
	if _, _, err := format.ParseTaskRef(m.Context); err != nil {
		return format.Decision{}, false, err.Error()
	}
	envelope := format.DecisionEnvelope{
		Kind:     m.Kind,
		Opens:    thread.OpensObligation(m.Kind, m.Labels),
		Priority: m.Priority,
		Notify:   m.Notify,
		Timers:   m.ReplyBy != "" || m.NewsBy != "",
	}
	if err := d.CheckEnvelope(envelope); err != nil {
		return format.Decision{}, false, err.Error()
	}
	return d, true, ""
}

// PermissionLearning reports whether labels mark a permission-learning
// question.
func PermissionLearning(labels []string) bool {
	return slices.Contains(labels, "permlearn")
}

// Options are the decision options the owner may pick on the board or in a
// terminal. A permission-learning question keeps only its block, deny and
// write options: the owner answers the others on the phone.
func Options(labels []string, options []format.DecisionOption) []format.DecisionOption {
	if !PermissionLearning(labels) {
		return options
	}
	return slices.DeleteFunc(slices.Clone(options), func(option format.DecisionOption) bool {
		return option.Label != permlearn.LabelBlock && option.Label != permlearn.DenyDecisionLabel() &&
			option.Label != permlearn.WriteDecisionLabel()
	})
}
