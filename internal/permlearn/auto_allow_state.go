package permlearn

import (
	"fmt"
	"io/fs"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// AutoAllowState is the durable settings-write state for one verified answer.
type AutoAllowState struct {
	Key       PatternKey
	Rule      string
	Added     bool
	Pending   bool
	Verified  bool
	Forgotten bool
}

// AutoAllowForQuestion returns the rule bound to a recorded allow answer. An
// empty Rule means an older remembered-only answer or a non-allow choice.
func AutoAllowForQuestion(root *fsq.DeliveryRoot, questionID string) (AutoAllowState, error) {
	state, err := readRecordedState(root)
	if err != nil {
		return AutoAllowState{}, err
	}
	for _, record := range state.Records {
		if record.Question == nil || record.Question.ID != questionID {
			continue
		}
		if record.Decision == nil {
			return AutoAllowState{}, ErrInvalidDecision
		}
		decision := *record.Decision
		if decision.Kind != KindAllow || decision.AutoAllowRule == "" {
			return AutoAllowState{}, nil
		}
		return AutoAllowState{Key: record.Key, Rule: decision.AutoAllowRule, Added: decision.RuleAdded,
			Pending: decision.RuleWritePending, Verified: decision.Applied, Forgotten: decision.AutoAllowForgotten}, nil
	}
	return AutoAllowState{}, fs.ErrNotExist
}

// BeginAutoAllow records write intent and ownership before settings can change.
// added is whether the writer found the exact rule absent. A crash after the
// write preserves a true ownership marker when a retry finds the rule present.
func BeginAutoAllow(root *fsq.DeliveryRoot, key PatternKey, rule string, added bool) error {
	return changeAutoAllow(root, key, rule, func(decision *Decision) error {
		if decision.AutoAllowForgotten {
			return ErrDecisionExists
		}
		if decision.Applied {
			return nil
		}
		if !decision.RuleWritePending || !decision.RuleAdded || added {
			decision.RuleAdded = added
		}
		decision.RuleWritePending = true
		return nil
	})
}

// FinishAutoAllow marks a rule applied only after the caller verified that the
// written settings contain its exact text.
func FinishAutoAllow(root *fsq.DeliveryRoot, key PatternKey, rule string) error {
	return changeAutoAllow(root, key, rule, func(decision *Decision) error {
		if decision.AutoAllowForgotten {
			return ErrDecisionExists
		}
		if !decision.RuleWritePending && !decision.Applied {
			return fmt.Errorf("auto-mode rule has no recorded write intent")
		}
		decision.Applied = true
		decision.RuleWritePending = false
		return nil
	})
}

// ForgetAutoAllow clears verification after the settings writer removed an
// AMQ-owned rule or confirmed that a pre-existing rule must remain.
func (s *Store) ForgetAutoAllow(key PatternKey, rule string) error {
	return changeAutoAllow(s.root, key, rule, func(decision *Decision) error {
		decision.Applied = false
		decision.RuleWritePending = false
		decision.AutoAllowForgotten = true
		return nil
	})
}

func changeAutoAllow(root *fsq.DeliveryRoot, key PatternKey, rule string, change func(*Decision) error) error {
	evicted, err := updateRecordedState(root, key, func(state *recordedState) (bool, error) {
		record, ok := state.Records[string(key)]
		if !ok || record.Decision == nil {
			return false, fs.ErrNotExist
		}
		decision := *record.Decision
		if decision.Kind != KindAllow || decision.AutoAllowRule == "" || decision.AutoAllowRule != rule {
			return false, ErrInvalidDecision
		}
		if err := change(&decision); err != nil {
			return false, err
		}
		record.Decision = &decision
		state.Records[string(key)] = record
		return true, nil
	})
	if err == nil {
		LogEvictions(evicted)
	}
	return err
}
