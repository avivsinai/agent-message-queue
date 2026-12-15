package permlearn

import (
	"encoding/hex"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Kind is an owner-selected response to one permission pattern.
type Kind string

const (
	KindAllow Kind = "allow"
	KindTool  Kind = "tool"
	KindTeach Kind = "teach"
	KindBlock Kind = "block"
)

const (
	LabelAllow       = "Allow and remember"
	legacyLabelAllow = "Allow (remember only)"
	LabelTool        = "Tool (remember only)"
	LabelTeach       = "Teach (remember only)"
	LabelBlock       = "Keep blocked"
)

// DecisionLabel is the exact owner-visible label for a learning choice.
func DecisionLabel(kind Kind) (string, bool) {
	switch kind {
	case KindAllow:
		return LabelAllow, true
	case KindTool:
		return LabelTool, true
	case KindTeach:
		return LabelTeach, true
	case KindBlock:
		return LabelBlock, true
	default:
		return "", false
	}
}

// OwnerProof records how the owner decided without retaining signed bytes or
// credential secrets. Terminal proof is supplied by ownerproof.GuardWrite.
type OwnerProof struct {
	Channel         string `json:"channel"`
	QuestionID      string `json:"question_id,omitempty"`
	QuestionDigest  string `json:"question_digest,omitempty"`
	OptionLabel     string `json:"option_label,omitempty"`
	AnswerMessageID string `json:"answer_message_id,omitempty"`
	EventID         string `json:"event_id,omitempty"`
}

// Decision is the first verified owner answer for one pattern. Applied means
// the exact AutoAllowRule was verified in user settings, not that Claude's
// classifier was run. RuleAdded records whether AMQ introduced that rule.
type Decision struct {
	Key                PatternKey `json:"key"`
	Kind               Kind       `json:"kind"`
	At                 time.Time  `json:"at"`
	Proof              OwnerProof `json:"proof"`
	AutoAllowRule      string     `json:"auto_allow_rule,omitempty"`
	RuleAdded          bool       `json:"rule_added,omitempty"`
	RuleWritePending   bool       `json:"rule_write_pending,omitempty"`
	Applied            bool       `json:"applied,omitempty"`
	AutoAllowForgotten bool       `json:"auto_allow_forgotten,omitempty"`
}

func validDigest(text string) bool {
	raw, err := hex.DecodeString(text)
	return err == nil && len(raw) == 32 && strings.ToLower(text) == text
}

func validMessageID(id string) bool {
	return id != "" && fsq.ValidateMessageFilename(id+".md") == nil
}

func kindOffered(event Event, kind Kind) bool {
	for _, offered := range Offered(Class(event)) {
		if offered == kind {
			return true
		}
	}
	return false
}

// Offered uses an allow-list of classes reviewed as safe for all four owner
// choices. Narrowing it later requires a migration: read-side validation
// intentionally rejects a stored decision that is no longer offered.
// Unknown, empty, and every hard class retain only "keep blocked".
func Offered(class RiskClass) []Kind {
	switch class {
	case RiskOther, RiskStop, RiskRemoteGit, RiskWrite:
		return []Kind{KindAllow, KindTool, KindTeach, KindBlock}
	default:
		return []Kind{KindBlock}
	}
}
