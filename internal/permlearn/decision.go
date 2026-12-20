package permlearn

import (
	"encoding/hex"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Kind is an owner-selected response to one permission pattern.
type Kind string

const (
	KindAllow       Kind = "allow"    // legacy remember-only answer
	KindTool        Kind = "tool"     // legacy remember-only answer
	KindTeach       Kind = "teach"    // legacy remember-only answer
	KindRemember         = KindAllow  // new writes keep the deployed allow kind
	kindRememberNew Kind = "remember" // read-only compatibility with earlier questions
	KindWrite       Kind = "write"
	KindBlock       Kind = "block"
)

const (
	LabelAllow       = "Allow (remember only)" // legacy remember-only answer
	LabelTool        = "Tool (remember only)"
	LabelTeach       = "Teach (remember only)"
	LabelRemember    = LabelAllow // new writes keep the deployed answer label
	labelRememberNew = "Remember only"
	LabelWrite       = "Remember and write user rule"
	LabelWritePrefix = format.DecisionSettingsConsentSummaryPrefix
	LabelBlock       = "Keep blocked"
	legacyLabelBlock = LabelBlock
	labelBlockNew    = "Deny"
)

// RememberOnly reports whether the decision records a choice without a settings write.
func RememberOnly(kind Kind) bool {
	switch kind {
	case KindAllow, KindTool, KindTeach, kindRememberNew:
		return true
	default:
		return false
	}
}

// DecisionLabel is the exact owner-visible label for a learning choice.
func DecisionLabel(kind Kind) (string, bool) {
	switch kind {
	case KindRemember:
		return LabelRemember, true
	case kindRememberNew:
		return labelRememberNew, true
	case KindWrite:
		return LabelWrite, true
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

// WriteDecisionLabel is the exact explicit settings-consent option.
func WriteDecisionLabel() string {
	return LabelWrite
}

// RememberOnlyDecisionLabel is the explicit no-settings choice in the new consent shape.
func RememberOnlyDecisionLabel() string { return labelRememberNew }

// DenyDecisionLabel is the explicit no-settings denial in the new consent shape.
func DenyDecisionLabel() string { return labelBlockNew }

// WriteDecisionSummary carries the exact rule, final path, durability and scope
// inside the signed option; the short label fits the phone's 40-codepoint cap.
func WriteDecisionSummary(question *Question) string {
	if question == nil {
		return ""
	}
	via := ""
	if question.SettingsVia != "" {
		via = " via " + question.SettingsVia
	}
	return LabelWritePrefix + question.AutoAllowRule + " User-wide, persistent classifier prose in " +
		question.SettingsPath + via + "; not an enforced project boundary."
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
	Key                PatternKey             `json:"key"`
	Kind               Kind                   `json:"kind"`
	At                 time.Time              `json:"at"`
	Proof              OwnerProof             `json:"proof"`
	AutoAllowRule      string                 `json:"auto_allow_rule,omitempty"`
	RuleAdded          bool                   `json:"rule_added,omitempty"`
	SettingsIdentity   *AutoAllowFileIdentity `json:"settings_identity,omitempty"`
	RuleWritePending   bool                   `json:"rule_write_pending,omitempty"`
	RuleAddIntent      bool                   `json:"rule_add_intent,omitempty"`
	Applied            bool                   `json:"applied,omitempty"`
	AutoAllowForgotten bool                   `json:"auto_allow_forgotten,omitempty"`
}

func validDigest(text string) bool {
	raw, err := hex.DecodeString(text)
	return err == nil && len(raw) == 32 && strings.ToLower(text) == text
}

func validMessageID(id string) bool {
	return id != "" && fsq.ValidateMessageFilename(id+".md") == nil
}

func kindOffered(event Event, kind Kind) bool {
	if kind == KindRemember || kind == kindRememberNew || kind == KindWrite {
		return len(Offered(Class(event))) > 1
	}
	for _, offered := range Offered(Class(event)) {
		if offered == kind {
			return true
		}
	}
	return false
}

// Offered retains legacy record-only validation values. kindOffered separately
// permits write consent for classes with more than a block choice; publication
// still requires an eligible exact rule before showing that write option.
func Offered(class RiskClass) []Kind {
	switch class {
	case RiskOther, RiskStop, RiskRemoteGit, RiskWrite:
		return []Kind{KindAllow, KindTool, KindTeach, KindBlock}
	default:
		return []Kind{KindBlock}
	}
}
