package board

import "time"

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
	Task       string     `json:"task"`
	Model      string     `json:"model"`
	Miss       string     `json:"miss"`
	MsgID      string     `json:"msg_id"`
	Round      int        `json:"round"`
	Severity   string     `json:"sev"`
	InBrief    *bool      `json:"in_brief"`
	Lead       string     `json:"lead"`
	ReviewedAt *time.Time `json:"reviewed_at"`
}
