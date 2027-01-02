// Package board builds the fleet board: work items from read-only sources,
// linked into cards over explicit same-work relations, placed into columns
// from structured fields only, and rendered as text or JSON.
//
// The core (link, column table, model) is pure: it takes values and returns
// values, with the clock passed in. Sources run commands; the core never
// touches the file system or starts a process.
package board

import (
	"context"
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

// State is the closed set every source maps into (design 3.2).
type State string

const (
	StateNeedsHuman  State = "needs_human"
	StateActive      State = "active"
	StateRequested   State = "requested"
	StateQueued      State = "queued"
	StateBlocked     State = "blocked"
	StateOpenUnowned State = "open_unowned"
	StatePlanned     State = "planned"
	StateDone        State = "done"
)

// OwnerKind says who holds the work. Unmapped means the source names someone
// the board cannot map; it is never "no owner".
type OwnerKind string

const (
	OwnerHuman    OwnerKind = "human"
	OwnerAgent    OwnerKind = "agent"
	OwnerUnmapped OwnerKind = "unmapped"
	OwnerNone     OwnerKind = "none"
	// OwnerContributor names a forge author no identity maps: a push by an
	// outside account is a person on every face ("contributor", "your
	// account"), never an unmapped tracker assignee.
	OwnerContributor OwnerKind = "contributor"
)

// RelationKind separates the one relation that merges cards from references
// that are only shown.
type RelationKind string

const (
	RelationSameWork RelationKind = "same_work"
	RelationRelated  RelationKind = "related"
)

// Item is one unit of work as a source reports it.
type Item struct {
	HostAttribution *Owner     `json:"host_attribution,omitempty"`
	NativeOwner     string     `json:"native_owner,omitempty"`
	Container       string     `json:"container,omitempty"`
	BindingRevision string     `json:"binding_revision,omitempty"`
	Namespace       string     `json:"namespace,omitempty"`
	Source          string     `json:"source"`
	Ref             Ref        `json:"ref"`
	Title           string     `json:"title"`
	State           State      `json:"state"`
	Owner           Owner      `json:"owner"`
	Requester       *Owner     `json:"requester,omitempty"`
	WaitsOn         []Owner    `json:"waits_on"`
	Reason          Reason     `json:"reason"`
	Relations       []Relation `json:"relations"`
	Evidence        []Evidence `json:"evidence"`
	UpdatedAt       time.Time  `json:"updated_at"`
	Structural      bool       `json:"structural"`

	// Mentions are candidate tokens from free text. The core keeps only those
	// that resolve to a verified ref, and only as related references.
	Mentions []Mention `json:",omitempty"`
	// Thread groups AMQ obligations of one session and thread as related.
	Thread *Ref `json:",omitempty"`
	// Obligation carries the typed fields AMQ actions are built from.
	Obligation *ObligationFacts `json:",omitempty"`
	// BeadCards carries the bead minimum (plain line, owner label, door)
	// for a tracker bead; nil for every other source.
	BeadCards *BeadCards `json:"bead_cards,omitempty"`
}

// trackerItemCounts uses the tracker status even when a linked PR changes
// the projected stage. A blocked stage alone does not prove an open dependency.
func trackerItemCounts(item Item, seat string) (bool, string) {
	if item.Source != "beads" || item.Ref.Kind != RefBead || item.Owner.Kind != OwnerAgent {
		return false, ""
	}
	status := evidenceValue(item, "status")
	if status == "" && item.State == StateActive {
		status = "in_progress"
	}
	var blockers []string
	for _, e := range item.Evidence {
		if e.Field == "open_blocker" && e.Value != "" {
			blockers = append(blockers, e.Value)
		}
	}
	return boardcontract.DispatchCardCounts(status, item.Owner.Handle, seat, evidenceValue(item, "issue_type"), blockers)
}

// Ref is a canonical identity; build it only with the constructors in ref.go.
type Ref struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// String is the canonical form, for example "bead:demo-a1b".
func (r Ref) String() string { return r.Kind + ":" + r.ID }

// Owner is a participant in an item.
type Owner struct {
	Kind    OwnerKind `json:"kind"`
	Handle  string    `json:"handle,omitempty"`
	Session string    `json:"session,omitempty"`
	Display string    `json:"display,omitempty"`
}

// Reason is why an item is in its state, and since when.
type Reason struct {
	Field string    `json:"field"`
	Text  string    `json:"text"`
	Since time.Time `json:"since"`
}

// Relation links an item to another ref.
type Relation struct {
	Kind     RelationKind `json:"kind"`
	To       Ref          `json:"to"`
	Basis    string       `json:"basis"`
	Inferred bool         `json:"inferred"`
}

// FieldDescription and FieldNotes carry a record's own prose in Evidence.Text.
const (
	FieldDescription = "description"
	FieldNotes       = "notes"
	// FieldSummary carries the prose a card's one-sentence Summary is cut from.
	FieldSummary = "summary"
	// FieldDoor carries the door label (one-way or two-way) in Evidence.Value,
	// and FieldPlainLine the description's first "In plain words:" sentence.
	FieldDoor      = "door"
	FieldPlainLine = "plain_line"
	// FieldLeaseExpiresAt carries an in-progress bead's lease expiry timestamp
	// in Evidence.At so silence checks can detect expired bd leases.
	FieldLeaseExpiresAt = "lease_expires_at"
)

// Bead label values of the bead minimum the board reads. LabelHuman is the
// native label `bd human list|respond|dismiss` works on; the door labels
// are ours.
const (
	LabelHuman      = "human"
	LabelDoorOneWay = "door:one-way"
	LabelDoorTwoWay = "door:two-way"
)

// BeadCards carries the bead minimum a card shows: whether the native
// human label names the owner, the door label, and the first
// "In plain words:" sentence. Missing names which part of the minimum the
// bead lacks; that is a note on the card's side sheet, never a floor
// problem. Sources that do not read the convention leave it nil.
type BeadCards struct {
	// Missing lists the parts of the minimum the bead does not carry.
	Missing []string `json:"missing,omitempty"`
	// PlainLine is the description's first "In plain words:" sentence.
	PlainLine string `json:"plain_line,omitempty"`
	// Door is one-way or two-way, from the door: label.
	Door string `json:"door,omitempty"`
	// Human is the native `human` label: the open task is the owner's to do.
	Human bool `json:"human,omitempty"`
}

// Evidence is one structured fact behind an item.
type Evidence struct {
	Source string    `json:"source"`
	Field  string    `json:"field"`
	Value  string    `json:"value"`
	Text   string    `json:"text,omitempty"`
	At     time.Time `json:"at"`
	// URL is an https link from a forge or provider; empty otherwise.
	URL string `json:"url,omitempty"`
}

// Mention is a candidate token found in free text.
type Mention struct {
	Token string
	Basis string
}

// ObligationFacts are the validated-later inputs of the AMQ answer actions.
type ObligationFacts struct {
	OpenerID         string
	Thread           string
	OwnerSession     string
	Destination      *Destination
	CompletionKind   string
	CompletionLabels []string
	AcknowledgeKind  string
}

// Destination is the route back to the requester, as AMQ reports it.
type Destination struct {
	Handle  string
	Session string
	Project string
}

// SourceStatus is the health of one source read.
type SourceStatus string

const (
	StatusOK          SourceStatus = "ok"
	StatusDegraded    SourceStatus = "degraded"
	StatusUnavailable SourceStatus = "unavailable"
	StatusDisabled    SourceStatus = "disabled"
)

// Coverage is what a result did not assess, even when its status is ok.
// Scope is the range the source reads by design, such as a declared
// lookback; it names what lies outside the read without making it partial.
type Coverage struct {
	Scope      string `json:"scope,omitempty"`
	Window     string `json:"window,omitempty"`
	Truncated  int    `json:"truncated"`
	Skipped    int    `json:"skipped"`
	Unresolved int    `json:"unresolved"`
	Detail     string `json:"detail,omitempty"`
}

// Partial reports whether anything was left unassessed.
func (c Coverage) Partial() bool {
	return c.Window != "" || c.Truncated > 0 || c.Skipped > 0 || c.Unresolved > 0
}

// SeatDoorbell is the managed seat's live-doorbell observation from doctor.
type SeatDoorbell struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// ProcessGone is exact launch-ticket and process evidence that the seat
	// ended. Missing or unverified evidence never sets it.
	ProcessGone bool `json:"process_gone,omitempty"`
}

// RosterEntry is one AMQ mailbox, keyed by (session, handle).
type RosterEntry struct {
	Session     string `json:"session"`
	Handle      string `json:"handle"`
	Human       bool   `json:"human"`
	ValidHandle bool   `json:"valid_handle"`
	// Counted is false when the unread and DLQ counts are unknown: doctor
	// --ops does not report the mailbox (not in the session's config.json),
	// or it reports and could not read it, and CountError says why. An
	// unknown count is never zero.
	Counted                bool    `json:"counted"`
	CountError             string  `json:"count_error,omitempty"`
	UnreadCount            int     `json:"unread_count"`
	OldestUnreadAgeSeconds float64 `json:"oldest_unread_age_seconds"`
	// EligibleCount and PassiveCount split UnreadCount by the wake rule:
	// only eligible mail may start a turn, passive mail never rings, so
	// only eligible mail marks a seat stalled. Filled by parseDoctorOps.
	// For an older amq whose doctor output has neither count while unread
	// is above zero, parseDoctorOps sets EligibleCount = UnreadCount and
	// OldestEligibleUnreadAgeSeconds = OldestUnreadAgeSeconds: the board
	// then behaves as it always has.
	EligibleCount                  int                    `json:"eligible_count"`
	PassiveCount                   int                    `json:"passive_count"`
	OldestEligibleUnreadAgeSeconds float64                `json:"oldest_eligible_unread_age_seconds,omitzero"`
	DLQCount                       int                    `json:"dlq_count"`
	PresenceStatus                 string                 `json:"presence_status,omitempty"`
	HookActivity                   *presence.HookActivity `json:"hook_activity,omitempty"`
	PresenceAgeSeconds             float64                `json:"presence_age_seconds"`
	PresenceSource                 string                 `json:"presence_source,omitempty"`
	NotifierStatus                 string                 `json:"notifier_status,omitempty"`
	NotifierMode                   string                 `json:"notifier_mode,omitempty"`
	NotifierReason                 string                 `json:"notifier_reason,omitempty"`
	DoorbellParked                 bool                   `json:"doorbell_parked,omitempty"`
	PiBridge                       string                 `json:"pi_bridge,omitempty"`
	DoorbellDelivery               *DoorbellDelivery      `json:"doorbell_delivery,omitempty"`
	Doorbell                       *SeatDoorbell          `json:"doorbell,omitempty"`
	// ProcessGoneAt is when this board first observed the current continuous
	// process_gone report. Newer seat activity rebuts that report as a hand
	// restart. It is board observation state, not doctor's process exit time.
	ProcessGoneAt          time.Time `json:"process_gone_at,omitzero"`
	OldestUnreadAt         time.Time `json:"oldest_unread_at,omitzero"`
	OldestEligibleUnreadAt time.Time `json:"oldest_eligible_unread_at,omitzero"`
	PresenceAt             time.Time `json:"presence_at,omitzero"`
	// LastSentAt is when the seat last sent a message, and LastReadAt when
	// it last read mail, as doctor --ops dated them at the AMQ read; zero
	// when doctor reports none.
	LastSentAt time.Time `json:"last_sent_at,omitzero"`
	LastReadAt time.Time `json:"last_read_at,omitzero"`
	// Harness is the harness AMQ recorded for the mailbox's identity; empty
	// when none is recorded.
	Harness string `json:"harness,omitempty"`
	// Role, Cwd and Model are the managed launch declaration facts joined
	// from the identity record for this exact (session, handle). Empty
	// means no managed launch supplied them, not a default role or model.
	Role  string `json:"role,omitempty"`
	Cwd   string `json:"cwd,omitempty"`
	Model string `json:"model,omitempty"`
	// Dialog is the seat's prompt-dialog state as doctor --ops reported it
	// (internal/cli's agentDialogState): state open, unconfirmed, none or
	// not_assessed; OpenedAt dates the earliest waiting prompt marker and
	// What names the tool or prompt kind. A seat with no dialog source is
	// not_assessed, never none. Nil when doctor reported no dialog object
	// (an older amq binary).
	Dialog *RosterDialog `json:"dialog,omitempty"`
	// StartedAt is when the seat's identity record was published (its
	// start or attach observed time), read from doctor --ops registration
	// JSON; zero when no record exists. It is fixed at start and never
	// refreshed by a wake, so it is a fact, though not work.
	StartedAt time.Time `json:"started_at,omitzero"`
	// LaunchIdentityConflict records disagreeing who/doctor launch
	// incarnations. It suppresses model confirmation without erasing an
	// independent team declaration or inventing a lower time bound.
	LaunchIdentityConflict bool `json:"launch_identity_conflict,omitempty"`
	// RetainedDialog records that the marker disappeared without later seat
	// activity. Projection keeps its incident explicitly unconfirmed.
	RetainedDialog bool `json:"retained_dialog,omitempty"`
	// DialogLostAt is the first observation that found a marker absent.
	// Recovery requires activity after this time, not merely after OpenedAt.
	// It outlives a newer prompt on the seat until such activity.
	DialogLostAt time.Time `json:"dialog_lost_at,omitzero"`
	// DialogClearedAt is the AMQ read that found the seat's dialog state to
	// be none, or a complete not_assessed for a Grok seat, including a Grok
	// seat that had no earlier prompt; see keepDialogClearTimes.
	DialogClearedAt time.Time `json:"dialog_cleared_at,omitzero"`
	// Note is the agent's own presence note: a self-report, never a fact
	// about its work.
	Note string `json:"note,omitempty"`
	// NoteAt dates the note itself, never the wake's LastSeen update.
	NoteAt string `json:"note_at,omitempty"`
}

// DoorbellDelivery reports generation-bound pi-bridge delivery evidence from
// amq doctor --ops. State is "queued", "claimed", "turn_running", or "held".
// A held bridge carries its cause and remedy in Summary; it is not active work.
type DoorbellDelivery struct {
	State      string `json:"state"`
	AttemptID  string `json:"attempt_id,omitempty"`
	Generation string `json:"generation,omitempty"`
	ObservedAt string `json:"observed_at,omitempty"`
	AgeSource  string `json:"age_source,omitempty"`
	AgeSeconds *int64 `json:"age_seconds,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Inspect    string `json:"inspect,omitempty"`
}

// RosterDialog is one seat's prompt-dialog facts from doctor --ops.
type RosterDialog struct {
	State      string  `json:"state"`
	OpenedAt   string  `json:"opened_at,omitempty"`
	AgeSeconds float64 `json:"age_seconds,omitempty"`
	Harness    string  `json:"harness,omitempty"`
	What       string  `json:"what,omitempty"`
	PromptID   string  `json:"prompt_id,omitempty"`
	// SelfReviewStalled reports a request that Codex is set to review
	// itself and that did not move on.
	SelfReviewStalled bool `json:"self_review_stalled,omitempty"`
}

// dialogHoldsSeat is the one predicate for "this dialog keeps a seat off
// the dormant fold": only a dialog whose state is open or unconfirmed
// does. The Floor's dormant row and the roster's quiet fold both read it,
// so a seat with doctor's real object (none or not_assessed) folds out in
// both places.
func dialogHoldsSeat(d *RosterDialog) bool {
	return d != nil && (d.State == "open" || d.State == "unconfirmed")
}

// LaunchCloseState is one read-only launch-close preview.
type LaunchCloseState struct {
	Outcome    string     `json:"outcome"`
	Generation string     `json:"generation,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	Binding    string     `json:"binding,omitempty"`
	ClosedAt   *time.Time `json:"closed_at,omitempty"`
}

// LaunchRebootState is the reboot eligibility published by session list.
type LaunchRebootState struct {
	Status     string `json:"status"`
	Generation string `json:"generation,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// SessionInfo is one AMQ session of the project.
type SessionInfo struct {
	Name   string             `json:"name"`
	Path   string             `json:"path,omitempty"`
	Agents []string           `json:"agents,omitempty"`
	Close  *LaunchCloseState  `json:"close,omitempty"`
	Reboot *LaunchRebootState `json:"reboot,omitempty"`
}

// Gate is the per-session count of unread messages in the reserved user
// inbox. It overlaps obligations and is never added to a card count.
type Gate struct {
	Session          string    `json:"session"`
	OpenCount        int       `json:"open_count"`
	OldestAgeSeconds float64   `json:"oldest_age_seconds"`
	OldestAt         time.Time `json:"oldest_at,omitzero"`
}

// Conversation is one harness session that an exact AMQ record ties to an
// agent of a session (amq session list --json conversations[]). State is
// ready, revoked, or uncertain; nothing in it is inferred from a cwd.
type Conversation struct {
	Session     string `json:"session"`
	Handle      string `json:"handle"`
	Provider    string `json:"provider"`
	ID          string `json:"id"`
	State       string `json:"state"`
	Source      string `json:"source"`
	SessionFile string `json:"session_file,omitempty"`
}

// AMQContext is what the AMQ source learns about the project itself.
type AMQContext struct {
	// BaseRoot names the base mailbox, whose empty session key separates it
	// from a named session. The action route re-verifies its committed identity.
	BaseRoot string   `json:"base_root,omitempty"`
	Project  string   `json:"project,omitempty"`
	Peers    []string `json:"peers,omitempty"`
	// PeerRootsGone names configured peers whose base root directory does
	// not exist: the source proves absence with its own stat, never by
	// reading the peer's state.
	PeerRootsGone []string       `json:"peer_roots_gone,omitempty"`
	Sessions      []SessionInfo  `json:"sessions"`
	Gates         []Gate         `json:"gates,omitempty"`
	Conversations []Conversation `json:"conversations,omitempty"`
	// SkippedSessions names the session directories that session list could
	// not read in this pass. Only the store's commit reads it.
	SkippedSessions []string `json:"-"`
}

// ClaudeUnboundList is structured fresh-reader evidence that a list needs
// an owner binding. Legacy display text never creates this record.
type ClaudeUnboundList struct {
	Home string `json:"home"`
	List string `json:"list"`
}

// Result is one source read.
type NativeScope struct {
	Complete        bool   `json:"complete"`
	BindingRevision string `json:"binding_revision,omitempty"`
}

type Result struct {
	NativeScopes             map[string]NativeScope `json:"native_scopes,omitempty"`
	UnboundClaudeLists       []ClaudeUnboundList    `json:"unbound_claude_lists,omitempty"`
	Namespace                string                 `json:"namespace,omitempty"`
	Items                    []Item
	Follows                  []OwnerFollow      `json:"follows,omitempty"`
	FollowsRead              bool               `json:"follows_read,omitempty"`
	FollowReadErrors         []FollowReadError  `json:"follow_read_errors,omitempty"`
	Instructions             []OwnerInstruction `json:"-"`
	InstructionsRead         bool               `json:"-"`
	InstructionsTruncated    int                `json:"-"`
	InstructionHistoryUnread bool               `json:"-"`
	Unrecorded               []OwnerCapture     `json:"-"`
	UnrecordedRead           bool               `json:"-"`
	Roster                   []RosterEntry
	AMQ                      *AMQContext
	Status                   SourceStatus
	// ReadFailed is true when the read of this source failed in this pass
	// (for several homes, at least one home read failed); its cards may be
	// from an earlier pass or absent. A healthy partial or unavailable
	// source is false.
	ReadFailed bool `json:"read_failed,omitempty"`
	// HomeAbsent records a source that is not set up here: no native tool
	// home on this machine, a home that holds no store of the source, or
	// nothing in this project that names the tracker. It is a typed fact
	// distinct from a present unreadable home or a failed source read.
	HomeAbsent bool `json:"home_absent,omitempty"`
	Detail     string
	Coverage   Coverage
	ObservedAt time.Time
	Version    string
	// BeadIDs maps the IDs observed by this Beads read to their stored statuses.
	BeadIDs map[string]string
	// Feeds lists the columns this source can fill, so an empty column names
	// the sources that did not fully assess it.
	Feeds []Column
	// CommitChecks retains the source's typed per-commit CI evidence for
	// history projections. It is not a task or repository declaration.
	CommitChecks []CommitChecks `json:"commit_checks,omitempty"`
	// RepositoryRoots maps declared local roots to their canonical forge
	// repository. The roots are private snapshot evidence, never board output.
	RepositoryRoots map[string]string `json:"repository_roots,omitempty"`
}

// Runner runs one argv in dir and returns stdout. It never uses a shell.
// RunLimited holds at most maxOut bytes of stdout: a command that writes more
// is stopped and its run is an error, so output is never buffered past the
// limit.
// OutputLimitError reports a command stopped at its stdout bound.
type OutputLimitError struct {
	Program string
	Max     int
}

func (e *OutputLimitError) Error() string {
	return fmt.Sprintf("%s: output over %d bytes", e.Program, e.Max)
}

type Runner interface {
	Run(ctx context.Context, dir string, argv []string) ([]byte, error)
	RunLimited(ctx context.Context, dir string, argv []string, maxOut int) ([]byte, error)
}

// Env is what a source may use.
type Env struct {
	Dir                     string
	HasInstructionLifecycle bool
	HasUnrecordedCapture    bool
	Now                     func() time.Time
	Run                     Runner
	LookPath                func(string) (string, error)
	IsDir                   func(string) bool
	// LabelKey is the store-bound identity for public path references.
	LabelKey []byte
}

// Source is one read-only provider of items.
type Source interface {
	Name() string
	// Discover says whether the source can be read here. When it cannot, the
	// result gives the reason in Detail, and HomeAbsent when the source is
	// not set up here, so nothing failed.
	Discover(env Env) (bool, Result)
	Read(ctx context.Context, env Env) Result
}

// BeadResolver resolves bead tokens that are not in the open set (closed
// beads keep their identity).
type BeadResolver interface {
	ResolveBeads(ctx context.Context, env Env, ids []string) (map[string]string, error)
}

// splitUnread returns the entry's EligibleCount and PassiveCount with the
// matching oldest-eligible age, normalizing any entry that has not yet
// split: an entry decoded from a legacy snapshot or hand-built without the
// new fields, where EligibleCount and PassiveCount are both zero but
// UnreadCount > 0. parseDoctorOps already applies the same fallback for an
// older doctor output; this helper covers the parallel read paths so a
// persisted or reconstructed RosterEntry behaves the same way.
func (e RosterEntry) splitUnread() (eligible int, passive int, oldestEligible float64, oldest float64) {
	eligible, passive = e.EligibleCount, e.PassiveCount
	oldestEligible, oldest = e.OldestEligibleUnreadAgeSeconds, e.OldestUnreadAgeSeconds
	if eligible == 0 && passive == 0 && e.UnreadCount > 0 {
		eligible = e.UnreadCount
		oldestEligible = oldest
	}
	return
}

func ageFromTime(now, at time.Time, legacyAge float64) float64 {
	if at.IsZero() || now.IsZero() {
		return legacyAge
	}
	return max(0, now.Sub(at).Seconds())
}
