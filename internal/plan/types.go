// Package plan computes work advice from a snapshot. It has no I/O or clock of
// its own: the same World always produces the same Plan.
package plan

import "time"

type Stage string

const (
	Ready    Stage = "ready"
	Backlog  Stage = "backlog"
	Building Stage = "building"
	Review   Stage = "review"
	Merge    Stage = "merge"
	Rework   Stage = "rework"
	Owner    Stage = "owner"
	Parked   Stage = "parked"
	Merged   Stage = "merged"
	Released Stage = "released"
)

type Size string

const (
	SizeUnknown Size = ""
	Small       Size = "S"
	Medium      Size = "M"
	Large       Size = "L"
)

type Priority int

const (
	PriorityUnknown Priority = -1
	P0              Priority = 0
	P1              Priority = 1
	P2              Priority = 2
	P3              Priority = 3
	P4              Priority = 4
)

type Verb string

const (
	Build   Verb = "build"
	Inspect Verb = "review"
	Repair  Verb = "rework"
	Wait    Verb = "wait"
	Release Verb = "release"
	Unstick Verb = "unstick"
)

// OpenBuildsPerWorker is the planner admission limit before a worker may
// pull another build. Explicitly parked items do not consume admission.
const OpenBuildsPerWorker = 2

// Item describes one unit of work. Holder is the seat that changed it last.
// Working names the seats that work on it now, in any stage: its builder,
// repairer, or readers. Each entry takes one worker. Read names the seats that
// gave a verdict in the current round.
type Item struct {
	ID             string    `json:"id"`
	Title          string    `json:"title,omitempty"` // for people; the plan does not read it
	Stage          Stage     `json:"stage"`
	Holder         string    `json:"holder,omitempty"`
	HolderUnknown  bool      `json:"holder_unknown,omitempty"`
	AuthorUnknown  bool      `json:"author_unknown,omitempty"`
	Assignee       string    `json:"assignee,omitempty"`
	AssigneeName   string    `json:"assignee_name,omitempty"`
	ExternalAuthor string    `json:"external_author,omitempty"`
	Asked          []string  `json:"asked,omitempty"`
	Since          time.Time `json:"since"`
	ReadySince     time.Time `json:"ready_since,omitzero"` // lower bound on the wait before a first start
	LastEvent      string    `json:"last_event,omitempty"`
	LastEventAt    time.Time `json:"last_event_at,omitzero"`
	OpenedAt       time.Time `json:"opened_at,omitzero"`
	Class          Size      `json:"class"`
	Priority       Priority  `json:"priority"`
	Blockers       []string  `json:"blockers,omitempty"`
	NeedsOwner     bool      `json:"needs_owner,omitempty"`
	OwnerGate      bool      `json:"owner_gate,omitempty"`
	OwnerApproved  bool      `json:"owner_approved,omitempty"`
	Parked         bool      `json:"parked,omitempty"`
	ParkedSince    time.Time `json:"parked_since,omitzero"`
	ParkedReason   string    `json:"parked_reason,omitempty"`
	Authors        []string  `json:"authors,omitempty"`
	Working        []string  `json:"working,omitempty"`
	Read           []string  `json:"read,omitempty"`
	Reviews        int       `json:"reviews"`
	Round          int       `json:"round,omitempty"`
}

func (i Item) reviews() int { return max(1, i.Reviews) }

// readersNeeded is the number of reviews that no seat gave or works on.
func (i Item) readersNeeded() int { return max(0, i.reviews()-len(i.Read)-len(i.Working)) }

// SeatID is the stable identity used by holders, authors and moves.
func SeatID(host, session, handle string) string { return host + "/" + session + "/" + handle }

type Seat struct {
	Host     string `json:"host"`
	Session  string `json:"session"`
	Handle   string `json:"handle"`
	Role     string `json:"role,omitempty"`
	Workers  int    `json:"workers"`
	Account  string `json:"account,omitempty"`
	External bool   `json:"external,omitempty"`
}

func (s Seat) id() string   { return SeatID(s.Host, s.Session, s.Handle) }
func (s Seat) workers() int { return max(0, s.Workers) }
func (s Seat) live() bool   { return !s.External && s.workers() > 0 }

// Window is one usage limit of an account, such as its 5 h or 7 d limit. Used
// is the used fraction, 0 to 1; nil is unknown. The use starts again at Reset.
type Window struct {
	Name   string        `json:"name"`
	Period time.Duration `json:"period"`
	Used   *float64      `json:"used"`
	ReadAt time.Time     `json:"read_at"`
	Reset  time.Time     `json:"reset"`
}

type Account struct {
	ID      string   `json:"id"`
	Windows []Window `json:"windows"`
}

type Machine struct {
	Host   string    `json:"host"`
	Load   *float64  `json:"load"`
	Cores  *int      `json:"cores"`
	ReadAt time.Time `json:"read_at"`
}

type OwnerState struct {
	OpenQuestions      int      `json:"open_questions"`
	OpenQuestionsKnown bool     `json:"open_questions_known"`
	AnswersPerDay      *float64 `json:"answers_per_day"`
}

// HistoryRow is one finished operation. Reviews is the number of reviews the
// item needed; Pass is set only for a review row.
type HistoryRow struct {
	Account string  `json:"account,omitempty"`
	Kind    Verb    `json:"kind"`
	Size    Size    `json:"size"`
	Hours   float64 `json:"hours"`
	// HoursUnknown keeps an outcome with no measured duration out of duration
	// estimates. Zero is a measured zero when this flag is false.
	HoursUnknown bool      `json:"hours_unknown,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	FinishedAt   time.Time `json:"finished_at,omitzero"`
	Reviews      int       `json:"reviews"`
	Round        int       `json:"round,omitempty"`
	Reviewer     string    `json:"reviewer,omitempty"`
	Pass         *bool     `json:"pass,omitempty"`
}

// ReleaseState describes one repository at the last forge read. A nil
// Running means the evidence cannot establish whether a release is due.
type ReleaseState struct {
	Repo       string    `json:"repo"`
	ReleasedAt time.Time `json:"released_at,omitzero"`
	Running    *bool     `json:"running"`
	Count      int       `json:"count"`
	Oldest     time.Time `json:"oldest,omitzero"`
}

type World struct {
	Project    string         `json:"project"`
	Host       string         `json:"host"`
	Now        time.Time      `json:"now"`
	Generation uint64         `json:"generation"`
	Items      []Item         `json:"items"`
	Seats      []Seat         `json:"seats"`
	Accounts   []Account      `json:"accounts,omitempty"`
	Machines   []Machine      `json:"machines,omitempty"`
	Owner      OwnerState     `json:"owner"`
	History    []HistoryRow   `json:"history,omitempty"`
	Releases   []ReleaseState `json:"releases,omitempty"`
}

type Reason struct {
	Code    string             `json:"code"`
	Numbers map[string]float64 `json:"numbers,omitempty"`
	Text    string             `json:"text"`
	WaitFor string             `json:"wait_for,omitempty"`
}

type Move struct {
	Seat    string `json:"seat"`
	Verb    Verb   `json:"verb"`
	Item    string `json:"item,omitempty"`
	Because Reason `json:"because"`
}

type StagePlan struct {
	Stage     Stage `json:"stage"`
	Open      int   `json:"open"`
	Ready     int   `json:"ready"`
	Blocked   int   `json:"blocked"`
	Backlog   int   `json:"backlog"`
	Available int   `json:"available"`
	Admission int   `json:"admission,omitempty"`
}

type Estimate struct {
	Name    string  `json:"name"`
	Hours   float64 `json:"hours"`
	Samples int     `json:"samples"`
}

type Unknown struct {
	Field  string `json:"field"`
	Item   string `json:"item,omitempty"`
	Seat   string `json:"seat,omitempty"`
	Effect string `json:"effect"`
}

type ReadyAge struct {
	Item  string  `json:"item"`
	Hours float64 `json:"hours"`
}

type Plan struct {
	Project    string      `json:"project"`
	Generation uint64      `json:"generation"`
	ComputedAt time.Time   `json:"computed_at"`
	Moves      []Move      `json:"moves"`
	Stages     []StagePlan `json:"stages"`
	Constraint string      `json:"constraint"`
	Estimates  []Estimate  `json:"estimates"`
	Unknown    []Unknown   `json:"unknown"`
	OldReady   []ReadyAge  `json:"old_ready,omitempty"`
	Notices    []string    `json:"notices,omitempty"`
}
