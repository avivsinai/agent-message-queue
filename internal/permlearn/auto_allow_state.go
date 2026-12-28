package permlearn

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// AutoAllowState is the durable settings-write state for one verified answer.
type AutoAllowState struct {
	Key              PatternKey
	Rule             string
	SettingsPath     string
	SettingsVia      string
	SettingsIdentity *AutoAllowFileIdentity
	Added            bool
	Pending          bool
	Verified         bool
	Forgotten        bool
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
		if decision.Kind != KindWrite || decision.AutoAllowRule == "" {
			return AutoAllowState{}, nil
		}
		if err := verifyDeliveredAutoAllowQuestion(root, record); err != nil {
			return AutoAllowState{}, err
		}
		return AutoAllowState{Key: record.Key, Rule: decision.AutoAllowRule, SettingsPath: record.Question.SettingsPath, SettingsVia: record.Question.SettingsVia, SettingsIdentity: record.Question.SettingsIdentity, Added: decision.RuleAdded,
			Pending: decision.RuleWritePending, Verified: decision.Applied, Forgotten: decision.AutoAllowForgotten}, nil
	}
	return AutoAllowState{}, fs.ErrNotExist
}

// VerifyDeliveredAutoAllowQuestion rechecks the exact owner-visible consent
// bytes and typed settings binding before a local writer records a choice.
func VerifyDeliveredAutoAllowQuestion(root *fsq.DeliveryRoot, record PatternState) error {
	return verifyDeliveredAutoAllowQuestion(root, record)
}

func verifyDeliveredAutoAllowQuestion(root *fsq.DeliveryRoot, record recordedPattern) error {
	if !ValidAutoAllowQuestionSettings(record.Question.SettingsPath, record.Question.SettingsVia) {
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
			!strings.Contains(string(data), "User settings file: "+record.Question.SettingsPath+"\n") ||
			record.Question.SettingsVia != "" && !strings.Contains(string(data), "via "+record.Question.SettingsVia+"\n") ||
			record.Question.SettingsIdentity == nil || !strings.Contains(string(data), "Settings file identity: "+record.Question.SettingsIdentity.Digest()+"\n") {
			return ErrInvalidDecision
		}
		message, err := format.ParseMessage(data)
		if err != nil {
			return ErrInvalidDecision
		}
		decision, ok, err := format.ParseDecision(message.Header.Context)
		if err != nil || !ok {
			return ErrInvalidDecision
		}
		for _, option := range decision.Options {
			if option.Label == WriteDecisionLabel() {
				if option.Summary != WriteDecisionSummary(record.Question) {
					return ErrInvalidDecision
				}
				return nil
			}
		}
		return ErrInvalidDecision
	}
	return fs.ErrNotExist
}

// AutoAllowForgetReason explains why an exact settings rule is retained.
type AutoAllowForgetReason string

const (
	AutoAllowForgetNone        AutoAllowForgetReason = ""
	AutoAllowForgetShared      AutoAllowForgetReason = "shared"
	AutoAllowForgetPreexisting AutoAllowForgetReason = "preexisting"
	AutoAllowForgetUncertain   AutoAllowForgetReason = "uncertain"
	AutoAllowForgetNotWritten  AutoAllowForgetReason = "not_written"
	AutoAllowForgetAlready     AutoAllowForgetReason = "already_forgotten"
)

// BeginAutoAllow records write intent before settings can change. Ownership
// is recorded only by FinishAutoAllow after exact verification.
func BeginAutoAllow(root *fsq.DeliveryRoot, key PatternKey, rule string, added bool, authorize ...func() (time.Time, error)) error {
	return changeAutoAllow(root, key, rule, func(decision *Decision) error {
		if decision.AutoAllowForgotten {
			return ErrDecisionExists
		}
		if decision.Applied {
			return nil
		}
		decision.RuleWritePending = true
		decision.RuleAddIntent = decision.RuleAddIntent || added
		return nil
	}, authorize...)
}

// FinishAutoAllow marks a rule applied only after the caller verified that the
// written settings contain its exact text.
func FinishAutoAllow(root *fsq.DeliveryRoot, key PatternKey, rule string, added bool, identity *AutoAllowFileIdentity, authorize ...func() (time.Time, error)) error {
	return changeAutoAllow(root, key, rule, func(decision *Decision) error {
		if decision.AutoAllowForgotten {
			return ErrDecisionExists
		}
		if !decision.RuleWritePending && !decision.Applied {
			return fmt.Errorf("auto-mode rule has no recorded write intent")
		}
		decision.Applied = true
		decision.RuleAdded = decision.RuleAdded || added || decision.RuleAddIntent
		decision.SettingsIdentity = identity
		decision.RuleWritePending = false
		decision.RuleAddIntent = false
		return nil
	}, authorize...)
}

// ForgetAutoAllow clears verification after the settings writer removed an
// AMQ-owned rule or confirmed that a pre-existing rule must remain.
func (s *Store) ForgetAutoAllow(key PatternKey, rule string) error {
	return changeAutoAllow(s.root, key, rule, func(decision *Decision) error {
		decision.Applied = false
		decision.RuleWritePending = false
		decision.RuleAddIntent = false
		decision.AutoAllowForgotten = true
		return nil
	})
}

func changeAutoAllow(root *fsq.DeliveryRoot, key PatternKey, rule string, change func(*Decision) error, authorize ...func() (time.Time, error)) error {
	evicted, err := updateRecordedState(root, key, func(state *recordedState) (bool, error) {
		if len(authorize) > 0 && authorize[0] != nil {
			if _, err := authorize[0](); err != nil {
				return false, err
			}
		}
		record, ok := state.Records[string(key)]
		if !ok || record.Decision == nil {
			return false, fs.ErrNotExist
		}
		decision := *record.Decision
		if decision.Kind != KindWrite || decision.AutoAllowRule == "" || decision.AutoAllowRule != rule {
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
