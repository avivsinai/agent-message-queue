package board

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
)

// NormalizeModelID trims outer whitespace and lowercases an ID, removes one
// trailing context tag, and removes a known provider prefix. It does not
// translate an ID into a different model version.
func NormalizeModelID(model string) string { return boardcontract.NormalizeModelID(model) }

// SameModel compares normalized model IDs. A declared Claude alias and a
// native full ID in its family describe the same model; other IDs compare
// exactly. Two full IDs never collapse into a family or prefix match.
func SameModel(a, b string) bool { return boardcontract.SameModel(a, b) }

const (
	ModelConfirmed           = boardcontract.ModelConfirmed
	ModelObserved            = boardcontract.ModelObserved
	ModelDeclaredUnconfirmed = boardcontract.ModelDeclaredUnconfirmed
	ModelUnknown             = boardcontract.ModelUnknown
)

// modelReasonMixed marks a task whose seat used more than one model.
const modelReasonMixed = "mixed_models"

// ModelAttributionUsable limits rate denominators to known model evidence.
// Unknown, mixed, and empty-model rows never enter these metrics.
func ModelAttributionUsable(model, status string) bool {
	return NormalizeModelID(model) != "" && (status == ModelConfirmed || status == ModelObserved || status == ModelDeclaredUnconfirmed)
}

// ModelHistory carries the report and its per-task evidence. Only typed
// message timestamps populate the times; a nil time or verdict stays unknown.
type ModelHistory struct {
	Report   ModelsReport   `json:"report"`
	Tasks    []ModelTask    `json:"tasks"`
	Findings []ModelFinding `json:"findings"`
	// Issues names the first malformed event IDs for diagnosis. These remain
	// outside the frozen report and task JSON envelopes.
	Issues        []string `json:"-"`
	InvalidEvents int      `json:"-"`

	// events retain exact native joins for delivery history without changing
	// the frozen report, task, and finding JSON envelopes.
	events          []modelEvent
	untaggedReviews int
	// Delivery history can retain valid rows when another typed event is
	// malformed. Source gaps still make the whole cohort unknown.
	deliveryCovered   bool
	deliveryOmissions map[string]int
	// reviewCycles is internal evidence for the optional retro review report.
	// Findings has tagged finding-level rows and cannot represent an empty pass.
	reviewCycles []retroReviewCycle
	// usageNote is the age of a stored usage answer that priced the tasks.
	usageNote string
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
	SettledAt    *time.Time `json:"settled_at"`
	Escaped      *bool      `json:"escaped"`
	FalseDone    bool       `json:"false_done"`
	Cost         ModelCost  `json:"cost"`
	Audited      bool       `json:"audited"`

	BriefChangedRounds int `json:"brief_changed_rounds"`
	// Private scope and owner roots keep same-named tasks and cost joins
	// session-local without exposing checkout paths in public JSON.
	key                modelTaskKey
	seatRoot, leadRoot string
	// unclear is set when an unclear event order removed the recorded delivery
	// and its model from the public fields.
	unclear *modelUnclearDelivery
	// fix and takeover retain any review cycle, not only the final verdict,
	// for aggregation. They are internal evidence, not additional JSON fields.
	fix, takeover bool
	briefRejected int
}

// modelUnclearDelivery keeps the first recorded delivery of a task whose event
// order is unclear, so that a report can say what its model rows lack.
type modelUnclearDelivery struct {
	at     time.Time
	models []string // of each seat that delivered at that time; "" when unknown
}

func modelTaskSettled(task ModelTask) bool {
	return task.FinalVerdict != nil && (*task.FinalVerdict == "pass" || *task.FinalVerdict == "takeover")
}

// ModelFinding is a typed model-quality tag on a reviewed task. Model and
// ModelStatus are the worker attribution shared with ModelTask by exact task
// ID. LeadModel and LeadModelStatus describe only the reviewer at review time;
// report rates and gates never group by the reviewer model. A finding without
// a real review timestamp cannot enter a clock-bounded measurement.
type ModelFinding struct {
	Task            string     `json:"task"`
	Model           string     `json:"model"`
	ModelStatus     string     `json:"model_status,omitempty"`
	ModelReason     string     `json:"model_reason"`
	LeadModel       string     `json:"lead_model,omitempty"`
	LeadModelStatus string     `json:"lead_model_status,omitempty"`
	Miss            string     `json:"miss"`
	MsgID           string     `json:"msg_id"`
	Round           int        `json:"round"`
	Severity        string     `json:"sev"`
	InBrief         *bool      `json:"in_brief"`
	Lead            string     `json:"lead"`
	ReviewedAt      *time.Time `json:"reviewed_at"`
	// key and delivery distinguish equal public task IDs and repeated rounds
	// across sessions. verdict supplies the exact aggregate miss source.
	key      modelTaskKey
	delivery int
	verdict  string
}
