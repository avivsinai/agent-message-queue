package board

import (
	"strings"
	"time"
)

// NormalizeModelID trims outer whitespace and lowercases a model ID. It does
// not infer aliases or translate an ID into a different model.
func NormalizeModelID(model string) string {
	return strings.ToLower(strings.TrimSpace(model))
}

const (
	ModelConfirmed           = "confirmed"
	ModelDeclaredUnconfirmed = "declared_unconfirmed"
	ModelUnknown             = "unknown"
)

// ModelHistory carries the report and its per-task evidence. Only typed
// message timestamps populate the times; a nil time or verdict stays unknown.
type ModelHistory struct {
	Report   ModelsReport
	Tasks    []ModelTask
	Findings []ModelFinding
}

// ModelTask is one delivered task. Pointers preserve unavailable evidence.
// Empty model, team, and seat strings are unknown identities, not shared
// identities that a collector may populate from another seat or message.
type ModelTask struct {
	Task         string     `json:"task"`
	Model        string     `json:"model"`
	ModelStatus  string     `json:"model_status,omitempty"`
	ModelReason  string     `json:"model_reason"`
	Team         string     `json:"team"`
	Seat         string     `json:"seat"`
	Lead         *string    `json:"lead"`
	RepoLabel    string     `json:"repo_label"`
	Size         *string    `json:"size"`
	Repo         *string    `json:"repo"`
	SHA          *string    `json:"sha"`
	DeliveredAt  *time.Time `json:"delivered_at"`
	FirstVerdict *string    `json:"first_verdict"`
	Rounds       int        `json:"rounds"`
	FinalVerdict *string    `json:"final_verdict"`
	Escaped      *bool      `json:"escaped"`
	FalseDone    bool       `json:"false_done"`
	Cost         ModelCost  `json:"cost"`
	Audited      bool       `json:"audited"`
}

// ModelFinding is a typed model-quality tag on a reviewed task. A finding
// without a real review timestamp cannot enter a clock-bounded measurement.
type ModelFinding struct {
	Task        string     `json:"task"`
	Model       string     `json:"model"`
	ModelStatus string     `json:"model_status,omitempty"`
	ModelReason string     `json:"model_reason"`
	Miss        string     `json:"miss"`
	MsgID       string     `json:"msg_id"`
	Round       int        `json:"round"`
	Severity    string     `json:"sev"`
	InBrief     *bool      `json:"in_brief"`
	Lead        string     `json:"lead"`
	ReviewedAt  *time.Time `json:"reviewed_at"`
}
