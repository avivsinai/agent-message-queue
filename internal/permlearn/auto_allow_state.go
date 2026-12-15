package permlearn

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// AutoAllowState is the durable settings-write state for one verified answer.
type AutoAllowState struct {
	Key          PatternKey
	Rule         string
	SettingsPath string
	Added        bool
	Pending      bool
	Verified     bool
	Forgotten    bool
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
		if err := verifyDeliveredAutoAllowQuestion(root, record); err != nil {
			return AutoAllowState{}, err
		}
		return AutoAllowState{Key: record.Key, Rule: decision.AutoAllowRule, SettingsPath: record.Question.SettingsPath, Added: decision.RuleAdded,
			Pending: decision.RuleWritePending, Verified: decision.Applied, Forgotten: decision.AutoAllowForgotten}, nil
	}
	return AutoAllowState{}, fs.ErrNotExist
}

func verifyDeliveredAutoAllowQuestion(root *fsq.DeliveryRoot, record recordedPattern) error {
	if !ValidAutoAllowSettingsPath(record.Question.SettingsPath) {
		return ErrInvalidDecision
	}
	name := record.Question.ID + ".md"
	for _, folder := range []string{"new", "cur"} {
		data, err := root.ReadFile("agents/" + thread.HumanHandle + "/inbox/" + folder + "/" + name)
		if err != nil {
			continue
		}
		digest := sha256.Sum256(data)
		if hex.EncodeToString(digest[:]) != record.Question.Digest ||
			!strings.Contains(string(data), "User settings file: "+record.Question.SettingsPath+"\n") {
			return ErrInvalidDecision
		}
		return nil
	}
	return fs.ErrNotExist
}

// AutoAllowForgetReason explains why an exact settings rule is retained.
type AutoAllowForgetReason string

const (
	AutoAllowForgetNone        AutoAllowForgetReason = ""
	AutoAllowForgetShared      AutoAllowForgetReason = "shared"
	AutoAllowForgetPreexisting AutoAllowForgetReason = "preexisting"
	AutoAllowForgetNotWritten  AutoAllowForgetReason = "not_written"
	AutoAllowForgetAlready     AutoAllowForgetReason = "already_forgotten"
)

// AutoAllowForgetAction reads the current decision and all references to the
// same rule in the same settings file. The caller holds that file's lock.
// The last forget may remove a rule introduced by any now-forgotten decision.
func (s *Store) AutoAllowForgetAction(key PatternKey, rule, settingsPath string) (bool, AutoAllowForgetReason, error) {
	state, err := readRecordedState(s.root)
	if err != nil {
		return false, AutoAllowForgetNone, err
	}
	record, ok := state.Records[string(key)]
	if !ok || record.Decision == nil || record.Question == nil {
		return false, AutoAllowForgetNone, fs.ErrNotExist
	}
	decision := *record.Decision
	if decision.Kind != KindAllow || decision.AutoAllowRule != rule || record.Question.SettingsPath != settingsPath {
		return false, AutoAllowForgetNone, ErrInvalidDecision
	}
	if decision.AutoAllowForgotten {
		return false, AutoAllowForgetAlready, nil
	}
	shared := false
	forgottenAdded := false
	canonicalPath := canonicalAutoAllowSettingsPath(settingsPath)
	for otherKey, other := range state.Records {
		if otherKey == string(key) || other.Decision == nil || other.Question == nil ||
			canonicalAutoAllowSettingsPath(other.Question.SettingsPath) != canonicalPath || other.Decision.AutoAllowRule != rule {
			continue
		}
		if other.Decision.AutoAllowForgotten {
			forgottenAdded = forgottenAdded || other.Decision.RuleAdded
		} else {
			shared = true
		}
	}
	if shared {
		return false, AutoAllowForgetShared, nil
	}
	if decision.RuleAdded || forgottenAdded {
		return true, AutoAllowForgetNone, nil
	}
	if !decision.Applied && !decision.RuleWritePending {
		return false, AutoAllowForgetNotWritten, nil
	}
	return false, AutoAllowForgetPreexisting, nil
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
