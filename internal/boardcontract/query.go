package boardcontract

import "time"

// QuerySchemaV1 is the versioned JSON contract shared by amq and amq-board
// query responses. Callers require this exact value and refuse mismatches.
const QuerySchemaV1 = "amq/board-query/v1"

// ConfigFileName is the user board configuration's name under the AMQ home.
const ConfigFileName = "board.json"

// DefaultLivenessWindow is how long observed seat activity counts as live.
const DefaultLivenessWindow = 30 * time.Minute

// Station states checked by reviewer capacity selection.
const (
	StationDialog     = "waits_on_dialog"
	StationLimit      = "limit_reached"
	StationModelError = "model_error"
	StationStalled    = "stalled"
	StationOff        = "off"
	StationUnknown    = "unknown"
)

const settledRequestBody = "This request needs nothing more; this done marker closes only its own request."

// SettledReplyBody is the body carried by the board's exact settlement reply.
func SettledReplyBody() string { return settledRequestBody }

// Participant identifies one AMQ actor in a board projection.
type Participant struct {
	Project string `json:"project,omitempty"`
	Session string `json:"session"`
	Handle  string `json:"handle"`
}

// Settlement is the exact reply plan for one stale-resolved request.
type Settlement struct {
	RequestID    string `json:"request_id"`
	Root         string `json:"root,omitempty"`
	RootIdentity string `json:"root_identity,omitempty"`
	Session      string `json:"session,omitempty"`
	OwedBy       string `json:"owed_by"`
	Requester    string `json:"requester,omitempty"`
	Reason       string `json:"reason"`
}

// ReviewerStation is the minimal station state needed to select an eligible
// reviewer for automatic amq handoff.
type ReviewerStation struct {
	Session     string `json:"session"`
	Handle      string `json:"handle"`
	State       string `json:"state"`
	StateWhy    string `json:"state_why,omitempty"`
	DialogOpen  bool   `json:"dialog_open,omitempty"`
	WakeLive    bool   `json:"wake_live,omitempty"`
	OpenReviews int    `json:"open_reviews,omitempty"`
}

// ReviewerCapacityResponse is the published board capacity snapshot returned by
// amq-board query reviewer-capacity.
type ReviewerCapacityResponse struct {
	Schema        string            `json:"schema"`
	Stale         bool              `json:"stale"`
	AMQReady      bool              `json:"amq_ready"`
	AMQObservedAt time.Time         `json:"amq_observed_at,omitzero"`
	Stations      []ReviewerStation `json:"stations"`
}

// StaleSettledCandidate is one stale-resolved request returned by amq-board
// query stale-settled.
type StaleSettledCandidate struct {
	Thread        string        `json:"thread"`
	Reason        string        `json:"reason"`
	SettleCommand string        `json:"settle_command"`
	SettleBy      []Participant `json:"settle_by,omitempty"`
	Settlement    *Settlement   `json:"settlement,omitempty"`
	NotYours      bool          `json:"not_yours,omitempty"`
}

// StaleSettledResponse is the response returned by amq-board query stale-settled.
type StaleSettledResponse struct {
	Schema     string                  `json:"schema"`
	Candidates []StaleSettledCandidate `json:"candidates"`
}

// ReviewerCapacityArgv builds the amq-board argv for query reviewer-capacity.
func ReviewerCapacityArgv(baseRoot, identity string) []string {
	args := []string{"query", "reviewer-capacity", "--root", baseRoot}
	if identity != "" {
		args = append(args, "--identity", identity)
	}
	return args
}

// StaleSettledArgv builds the amq-board argv for query stale-settled.
func StaleSettledArgv(baseRoot, identity, me, session, callerRoot string, owedBy []string, dryRun bool) []string {
	args := []string{"query", "stale-settled", "--root", baseRoot}
	if identity != "" {
		args = append(args, "--identity", identity)
	}
	args = append(args, "--me", me, "--session", session, "--target-root", callerRoot)
	if dryRun {
		args = append(args, "--dry-run")
	}
	for _, h := range owedBy {
		args = append(args, "--owed-by", h)
	}
	return args
}
