package board

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Schema names the JSON face.
const Schema = "amq/board/v3"

// MarshalJSON publishes usage aggregates without the native session IDs
// retained in the private snapshot for Floor evidence.
func (m Model) MarshalJSON() ([]byte, error) {
	m = publicPathModel(m)
	m.Usage = publicUsageView(m.labelKey, m.Usage)
	type publicModel Model
	return json.Marshal(publicModel(m))
}

// OwnerAuditSettings controls manual owner-audit proposals. Disabled is the default.
type OwnerAuditSettings struct {
	Enabled     bool
	MaxFindings int
}

// NotificationSettings controls local owner alerts. Popup is "off" or
// "blocking"; empty selects "off".
type NotificationSettings struct {
	Popup string
}

// OpenSettings controls coordinator board startup. Enabled defaults to true.
type OpenSettings struct {
	Enabled bool
}

const NotificationPopupBlocking = "blocking"

// Config holds the board's display settings and trusted team choices.
type Config struct {
	// TeamRoots comes only from the user board file. Its paths and provider
	// choices are server-side authority, not fields the browser can submit.
	TeamRoots []TeamRepository `json:"-"`
	// Pages is the ordered set of HTML views. Empty shows defaultPages.
	Pages []string
	// LandingView is the initial HTML view. Empty selects the first primary view.
	LandingView string
	// DisplayTitle changes only the visible page name, not project identity.
	DisplayTitle string            `json:"-"`
	ReviewRoutes map[string]string `json:",omitempty"` // GitHub repository to session/handle.
	// ObligationMaxAge is the validated thread-open duration. Empty selects the default.
	ObligationMaxAge string
	LivenessWindow   time.Duration
	StaleAfter       time.Duration
	// ReadyGrace is how long a ready card must wait with a seat before the
	// check may read the seat neglecting it. Empty selects the default.
	ReadyGrace time.Duration
	// ShippedWindow is how long finished work stays in the Flow Shipped
	// stage before it is only in History.
	ShippedWindow time.Duration
	// DecidedWindow is how long a recorded decision stays in the Inbox's
	// "Decided without you" list, from its recorded creation time. Zero
	// selects the default.
	DecidedWindow time.Duration
	// DialogWait is how long an open prompt marker must wait before the
	// floor problem and the blocking Inbox row appear.
	DialogWait time.Duration
	// OwnerQuestionReminder is how long an owner question without an explicit
	// deadline waits before reply_overdue. Zero disables the default deadline.
	OwnerQuestionReminder time.Duration
	// AnswerHold is how long the page waits before it sends an answer.
	// Zero sends at once.
	AnswerHold time.Duration
	// DailyDigest is the optional host-local wall time for one owner digest.
	// Empty disables it. It is server-only configuration, not a page fact.
	DailyDigest string `json:"-"`
	// RetroMail opts in to the scheduled owner notice.
	RetroMail     bool `json:"-"`
	OwnerAudit    OwnerAuditSettings
	Notifications NotificationSettings
	Open          OpenSettings `json:"-"`
}

// DialogWaitDefault is how long an open prompt marker must wait before the
// floor problem and the blocking Inbox row appear; Config.DialogWait
// overrides it and floor.go reads the config value.
const DialogWaitDefault = 3 * time.Minute

// DefaultConfig is the configuration when no file sets one.
func DefaultConfig() Config {
	return Config{TeamRoots: []TeamRepository{}, LivenessWindow: boardcontract.DefaultLivenessWindow, StaleAfter: 36 * time.Hour, ReadyGrace: 15 * time.Minute, ShippedWindow: 7 * 24 * time.Hour, DialogWait: DialogWaitDefault, DecidedWindow: 24 * time.Hour, AnswerHold: 15 * time.Second, OwnerAudit: OwnerAuditSettings{MaxFindings: 5}, Open: OpenSettings{Enabled: true}}
}

// NamedResult is one source's read, in source order.
type NamedResult struct {
	Name   string
	Result Result
}

// Input is everything the model is built from. Build is pure.
type Input struct {
	Results []NamedResult
	// Known maps every verified bead id (open, and closed ones resolved for
	// mentions) to its status.
	Known   map[string]string
	Config  Config
	Now     time.Time
	Version string
	// SelfRefresh is evidence from a publisher with this capability. Its
	// absence is the pre-self-refresh publisher record.
	SelfRefresh bool `json:"self_refresh,omitempty"`
	Dir         string
}

// Model is the board: what every face renders.
type Model struct {
	// BaseRoot identifies the authenticated queue. Public copy commands resolve
	// it from the owner's project folder instead of exposing its absolute path.
	BaseRoot string `json:"-"`

	baseRootInput     string
	externalMailboxes launch.ExternalMailboxes
	followsKnown      bool
	followsRead       bool
	ownerFollows      []OwnerFollow
	followReadErrors  []FollowReadError

	// Known contains resolved bead statuses so stopped-seat notices can
	// draft moves only for work a bead source proves is still open.
	Known      map[string]string    `json:"-"`
	Catalogue  []TaskCatalogueEntry `json:"catalogue"`
	Redirects  map[string]string    `json:"redirects"`
	Historical []Card               `json:"historical"`
	Schema     string               `json:"schema"`
	Generation uint64               `json:"generation,omitempty"`
	// OverlayRevision changes when owner-only overlay content or its degraded
	// state changes. It is an opaque hash, never overlay words.
	OverlayRevision string    `json:"overlay_revision,omitempty"`
	PublishedAt     time.Time `json:"published_at,omitempty"`
	ConfirmedAt     time.Time `json:"confirmed_at,omitzero"`
	// Stale says the confirmed publication is older than Config.LivenessWindow.
	// They remain a valid historical view, not facts about the floor now.
	Stale               bool  `json:"stale"`
	PublishedAgeSeconds int64 `json:"published_age_seconds"`
	// Refresh explains a requested view pass that left the publication stale.
	Refresh             *PublicationRefresh `json:"refresh,omitempty"`
	Config              Config              `json:"-"`
	labelKey            []byte
	dialogOverlayBase   string
	dialogOverlayFolded bool
	freshness           Freshness
	// Asks are the open human obligations and timed agent obligations.
	Asks []Ask `json:"asks"`
	// openWork records every non-human open todo and review_request obligation
	// (timed or untimed) so idle-seat and silence checks see active work.
	openWork []openWorkAsk
	// mergedReviews records open local review_request obligations whose exact
	// bound head merged onto the default branch; Check turns them into one
	// settle line for the requester instead of reviewer nudges or withdrawals.
	mergedReviews []mergedReviewAsk
	// obligations is the retained reduction used by Requests and the folded
	// older-obligation presentation. It never becomes current open work.
	obligations   map[string][]*thread.Obligation
	requestedPRs  map[string]bool        // Linked PR refs with an open AMQ request held by a live seat.
	openReviewPRs map[string]bool        // Linked PR refs with an open, uncancelled AMQ review request.
	reviewedPRs   map[string]amqPRReview // Open PR refs with AMQ review_response observations.
	// UnreachableRequesters groups the asks whose requester project cannot
	// be reached from this project: not a configured peer, or a peer whose
	// base root is gone. One record per project, asks newest first. Such an
	// ask is never overdue: nobody can answer it, so it is a fact on the
	// Requests view and the Floor, not a check problem.
	UnreachableRequesters []UnreachableRequester `json:"unreachable_requesters,omitempty"`
	// SeenTasks holds the task references open questions name in
	// context.task_ref, matched by exact equality; the Inbox fold and the
	// decision_without_options rule share it.
	SeenTasks map[string]bool `json:"-"`
	// AnsweredDoors holds the task references an answered one-way question
	// named; the door_without_go rule drops exactly these.
	AnsweredDoors map[string]bool `json:"-"`
	withdrawnPRs  map[string]bool
	// Instructions are promoted owner records and their read-only lifecycle.
	Instructions             []OwnerInstruction `json:"instructions"`
	InstructionsRead         bool               `json:"instructions_read"`
	InstructionsTruncated    int                `json:"instructions_truncated,omitempty"`
	InstructionHistoryUnread bool               `json:"instruction_history_unread,omitempty"`
	Unrecorded               []OwnerCapture     `json:"-"`
	UnrecordedRead           bool               `json:"-"`
	// Inbox is what waits on the owner; Needs you counts its items.
	Inbox Inbox `json:"inbox"`
	// Followed holds the quiet "Opened elsewhere" board group when enabled.
	Followed *FollowedView `json:"followed,omitempty"`
	// Decisions are retained decision records, including older and one-way
	// records that never appear among the Inbox's overrule actions.
	Decisions DecisionView `json:"decisions"`
	// TeamPage is prepared only for the Team view. Selected machine facts
	// come through its ViewSpec rather than serializing presentation labels.
	TeamPage TeamViewPage `json:"-"`
	// Requests are the recorded request messages with their observations
	// and attributed opinions, outside task and work counts.
	Orders   []StandingOrder `json:"orders"`
	Requests RequestView     `json:"requests"`
	// ToolApprovals is optional companion data from an authorized gate
	// reader. It is never inferred from message text.
	ToolApprovals *ToolApprovals `json:"tool_approvals,omitempty"`
	// ToolPermissions is decided permission-learning data from the queue roots
	// already admitted by board membership. Pending records stay in the Inbox.
	ToolPermissions *ToolPermissions `json:"tool_permissions,omitempty"`
	// Passkey is the state of the owner's key file. It names no key and no
	// path.
	Passkey     *passkey.Status `json:"passkey,omitempty"`
	GeneratedAt time.Time       `json:"generated_at"`
	Version     string          `json:"version"`
	// Dir is private routing evidence. Public faces use projectLabel instead.
	Dir      string   `json:"-"`
	Project  string   `json:"project,omitempty"`
	Sessions []string `json:"sessions"`
	// LaunchSessions carries managed launch facts for team actions.
	LaunchSessions []SessionInfo `json:"launch_sessions,omitempty"`
	Sources        []SourceView  `json:"sources"`
	Columns        []ColumnView  `json:"columns"`
	Next           []NextAction  `json:"next"`
	// Unreleased is one summary per repository, shared by Next and Flow.
	Unreleased []UnreleasedSummary `json:"unreleased,omitempty"`
	Gates      []Gate              `json:"operator_gates"`
	Roster     []RosterSession     `json:"roster"`
	RosterNote string              `json:"roster_note,omitempty"`
	Usage      *UsageView          `json:"usage,omitempty"`
	// usageMeasuredAt is the acquisition clock for the usage view. It is
	// private check evidence; zero means the read's age is unknown.
	usageMeasuredAt time.Time
	// MachineHistoryData is local-only history. It contains source attribution
	// and must never enter project JSON. MachineHistory is its safe projection.
	MachineHistoryData *usage.HistoryViewSnapshot `json:"-"`
	// RemoteUsage holds the readings of the owner's other computers. Set it
	// before the history; MachineHistory is its safe projection too.
	RemoteUsage        []RemoteUsage   `json:"-"`
	MachineHistory     *MachineHistory `json:"machine_history,omitempty"`
	historyWindow      string
	historyPublication machineHistoryPublicationInfo
	historyReadFailure bool
	// Models is optional model-quality data attached by its collector.
	Models *ModelsReport `json:"models,omitempty"`
	// UsageState is "off" when the board configuration turns the usage
	// read off; see Snapshot.UsageState. Any other value, including the
	// empty string an older snapshot wrote, means nothing: the reasons
	// read the usage view itself.
	UsageState string `json:"usage_state,omitempty"`
	// Flow is the lifecycle view: every current card in one stage. Its
	// card IDs name cards in Columns, Historical (recently shipped), or
	// Forge.
	Flow []StageView `json:"flow"`
	// Forge holds the forge items that no task claims as the same work.
	// They are Flow cards only: never tasks, never attachable, outside task
	// counts.
	Forge []Card `json:"forge_cards"`
	// Stations are the Floor: one per agent seat with recent evidence, by
	// session in roster order, then in state table order. Every other agent
	// mailbox is counted in Dormant.
	Stations []Station          `json:"stations"`
	Dormant  []DormantMailboxes `json:"dormant_mailboxes"`
	Coders   *CodersView        `json:"coders,omitempty"`
	// RemovableWorktrees lists linked worktrees whose HEAD is reachable from
	// origin's default branch and that have no modified or untracked files.
	RemovableWorktrees []RemovableWorktree `json:"removable_worktrees,omitempty"`
	// Conversations are the harness sessions AMQ records tie to agents; they
	// attribute usage to workers.
	Conversations []Conversation `json:"-"`
	// queueMembership is read from the verified AMQ source during Build.
	// It stays in memory so tool approval roots never come from a browser.
	queueMembership *AMQContext
}

// What the usage read's configuration is. UsageOff is the board
// configuration turning the usage read off; it is the only stored word.
// A read that ran proves itself per provider through its view.
const (
	UsageOff = "off"
)

// SourceView is one token of the sources strip.
type SourceView struct {
	Name   string       `json:"name"`
	Feeds  []Column     `json:"feeds,omitempty"`
	Status SourceStatus `json:"status"`
	// ReadFailed says the read of this source failed in this pass (for
	// several homes, at least one home read failed); its cards may be from
	// an earlier pass or absent.
	ReadFailed         bool      `json:"read_failed,omitempty"`
	HomeAbsent         bool      `json:"home_absent,omitempty"`
	Detail             string    `json:"detail,omitempty"`
	Partial            bool      `json:"partial"`
	Coverage           Coverage  `json:"coverage"`
	ObservedAt         time.Time `json:"observed_at"`
	Version            string    `json:"version,omitempty"`
	unboundClaudeLists []ClaudeUnboundList
	baseRoot           string
	labelKey           []byte
}

// ColumnView is one attention column.
type ColumnView struct {
	ID    Column `json:"id"`
	Title string `json:"title"`
	Cards []Card `json:"cards"`
	Empty string `json:"empty,omitempty"`
}

// Card is one unit of work with all its evidence.
type Card struct {
	Inferred         bool              `json:"inferred,omitempty"`
	Cancelled        bool              `json:"owner_cancelled,omitempty"`
	HistoryStatus    string            `json:"history_status,omitempty"`
	ModelAttachments []ModelAttachment `json:"model_attachments,omitempty"`
	Authority        string            `json:"authority,omitempty"`
	SourceFacts      []AliasFact       `json:"source_facts,omitempty"`
	Historical       bool              `json:"historical,omitempty"`
	ID               string            `json:"id"`
	Aliases          []string          `json:"aliases,omitempty"`
	Attachments      []Attachment      `json:"attachments,omitempty"`
	Column           Column            `json:"column"`
	Title            string            `json:"title"`
	Summary          string            `json:"summary,omitempty"`
	Refs             []Ref             `json:"refs"`
	Reason           Reason            `json:"reason"`
	ReasonSource     string            `json:"reason_source"`
	SourceObservedAt time.Time         `json:"source_observed_at"`
	Owners           []Owner           `json:"owners"`
	WaitsOn          []Owner           `json:"waits_on"`
	Requester        *Owner            `json:"requester,omitempty"`
	Marks            []string          `json:"marks"`
	Related          []Token           `json:"related"`
	// Contested names the same-work targets a second bead claims too: the
	// join is refused and the card says so in words (design 4.3).
	Contested []Ref     `json:"contested,omitempty"`
	Actions   []Action  `json:"actions"`
	Items     []Item    `json:"items"`
	UpdatedAt time.Time `json:"updated_at"`
	// Stage, StageSince, StageEntered, Flags and CI are the card's Flow
	// facts; see flow.go. StageSince orders the stage: it is the deciding
	// fact's since, which for a task that is not started and not closed is
	// its last edit, and for a pull request its creation when the source
	// has no later fact. StageEntered is when the card entered the stage, and is
	// zero when no source records that time; only it is a time in the stage.
	Stage        Stage     `json:"stage,omitempty"`
	StageSince   time.Time `json:"stage_since,omitzero"`
	StageEntered time.Time `json:"stage_entered,omitzero"`
	// OpenedAt is when the card's open pull request was created. It is not
	// the time in stage and never orders or ranks a card.
	OpenedAt time.Time `json:"opened_at,omitzero"`
	Flags    []Flag    `json:"flags,omitempty"`
	CI       CI        `json:"ci,omitempty"`
	// Facts are the card's per-member fact lines, one per forge member in
	// Link order: "PR #1664 ● CI
	// green", "Issue #1660". The tracker item IS the card and speaks in
	// its own title; only its forge members speak here.
	Facts          []string        `json:"facts,omitempty"`
	ReviewVerdicts []ReviewVerdict `json:"review_verdicts,omitempty"`
	// Epic is the card's parent epic when its bead carries one (bead
	// an epic is not a card; the child
	// says "Part of: <title> (<d> of <t> done)".
	Epic  *EpicRef `json:"epic,omitempty"`
	stale bool
	// current is set for a task that is not cancelled and still reported,
	// so recent finished work can reach Flow from History.
	current bool
}

// Door values a card can carry, as words; the labels live on the bead and
// in format.Decision.
const (
	DoorOneWay = "one-way"
	DoorTwoWay = "two-way"
)

// cardBeadConvention reads the bead minimum off the card's authority
// bead (the first item that carries the convention facts). Nil when no
// bead of the card reads the convention.
func cardBeadConvention(c Card) *BeadCards {
	for _, it := range c.Items {
		if it.BeadCards != nil {
			return it.BeadCards
		}
	}
	return nil
}

// cardDoor reads the door label off the card's authority bead; empty when
// the card has no convention facts. One-way rides the card as a mark on
// every face, and the floor check watches its go.
func cardDoor(c Card) string {
	if bc := cardBeadConvention(c); bc != nil {
		return bc.Door
	}
	return ""
}

// EpicRef names one epic: its bead id, title, and how many of its child
// beads in the snapshot are done.
type EpicRef struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Done  int    `json:"done"`
	Of    int    `json:"of"`
}

// RosterSession is one session's agents. Quiet agents are folded.
type RosterSession struct {
	Session string        `json:"session"`
	Agents  []RosterAgent `json:"agents"`
	Quiet   []RosterAgent `json:"quiet"`
}

// RosterAgent is one chip.
type RosterAgent struct {
	modelError string
	modelStop  usage.PiModelStop
	RosterEntry
	Liveness    string  `json:"liveness,omitempty"`
	Obligations int     `json:"obligations"`
	Action      *Action `json:"action,omitempty"`
	Usage       []Usage `json:"usage,omitempty"`
	// LimitReached is set while the worker's harness account reports a
	// reached limit. It is a roster flag, never a column.
	LimitReached *usage.Limit `json:"limit_reached,omitempty"`
	// AccountActiveAt is the newest spend record of the limited account on
	// any of its sessions. A reached limit is account-wide, so a record
	// after the limit was read shows the account served requests since.
	AccountActiveAt time.Time `json:"account_active_at,omitzero"`
	// HasReadyRecord is set when an AMQ record in the ready or revoked
	// state ties a native session id to this seat. The usage mapping comes
	// from exactly these records, so a seat with one and no usage row has
	// its session file outside every folder the board reads - unless the
	// read listed the id, which is reason (a) with no rows yet.
	HasReadyRecord bool `json:"-"`
	// ReadyProvider and ReadySessionID are the ready record's provider and
	// native session id: the evidence reason (a) reads, whatever the
	// roster's harness name says. Empty without HasReadyRecord.
	ReadyProvider  string `json:"-"`
	ReadySessionID string `json:"-"`
}

// MarshalJSON keeps private harness hook facts and the launch working directory
// available in memory without publishing them. Snapshot.Input keeps the
// original roster for identity joins and later projections.
func (a RosterAgent) MarshalJSON() ([]byte, error) {
	a.HookActivity = publicHookActivity(a.HookActivity)
	a.Cwd = ""
	type publicRosterAgent RosterAgent
	return json.Marshal(publicRosterAgent(a))
}

var titlePriority = map[string]int{"beads": 0, "github": 1, "amq": 2}

func hasLiveSessionSeat(roster []RosterEntry, cfg Config, session string, readTime time.Time, closedAt *time.Time) bool {
	for _, seat := range roster {
		if seat.Session != session || seat.Human {
			continue
		}
		if seat.PresenceSource == "notifier_live" {
			return true
		}
		// Activity before the close belongs to the closed generation. Later
		// activity proves that this unbound session is still in use.
		activityAt := seat.PresenceAt
		if activityAt.IsZero() {
			activityAt = readTime.Add(-time.Duration(seat.PresenceAgeSeconds * float64(time.Second)))
		}
		if closedAt != nil && !activityAt.After(*closedAt) {
			continue
		}
		if seat.PresenceStatus != "" && seat.PresenceStatus != "unknown" && seat.PresenceAgeSeconds < cfg.LivenessWindow.Seconds() {
			return true
		}
	}
	return false
}

func hasLaunchEvidence(session SessionInfo, conversations []Conversation) bool {
	if session.Reboot != nil && session.Reboot.Status == "eligible" && session.Reboot.Generation != "" {
		return true
	}
	for _, conversation := range conversations {
		if conversation.Session == session.Name && conversation.Source == "launch" && conversation.ID != "" {
			return true
		}
	}
	return false
}

// Build turns source results into the board model.
func Build(in Input) Model {
	m := Model{
		Schema:       Schema,
		GeneratedAt:  in.Now.UTC(),
		Known:        in.Known,
		Version:      in.Version,
		Dir:          in.Dir,
		Sessions:     []string{},
		Instructions: []OwnerInstruction{},
		Asks:         []Ask{},
		Gates:        []Gate{},
		Roster:       []RosterSession{},
	}
	var amqCtx *AMQContext
	var roster []RosterEntry
	observed := map[string]time.Time{}
	var items []Item
	amqStatus := StatusUnavailable
	amqDetail := ""
	for _, nr := range in.Results {
		r := nr.Result
		m.Sources = append(m.Sources, SourceView{
			Name: nr.Name, Feeds: r.Feeds, Status: r.Status, ReadFailed: r.ReadFailed, HomeAbsent: r.HomeAbsent, Detail: r.Detail, Partial: r.Coverage.Partial(),
			Coverage: r.Coverage, ObservedAt: r.ObservedAt, Version: r.Version, unboundClaudeLists: r.UnboundClaudeLists,
		})
		observed[nr.Name] = r.ObservedAt
		if nr.Name == "amq" {
			amqStatus, amqDetail = r.Status, r.Detail
			m.followsKnown = true
			m.followsRead = r.FollowsRead
			m.ownerFollows = slices.Clone(r.Follows)
			m.followReadErrors = slices.Clone(r.FollowReadErrors)
			m.InstructionsRead = r.InstructionsRead
			m.InstructionsTruncated = r.InstructionsTruncated
			m.InstructionHistoryUnread = r.InstructionHistoryUnread
			m.UnrecordedRead = r.UnrecordedRead
			if r.AMQ != nil {
				amqCtx = r.AMQ
			}
			roster = r.Roster
		}
		for _, instruction := range r.Instructions {
			instruction.Words = picture.RedactBody(instruction.Words)
			instruction.Reason = picture.RedactBody(instruction.Reason)
			instruction.Overdue = ownerInstructionIsOverdue(instruction, in.Now)
			m.Instructions = append(m.Instructions, instruction)
		}
		m.Unrecorded = append(m.Unrecorded, r.Unrecorded...)
		for _, it := range r.Items {
			it.Source = nr.Name
			if nr.Name == "beads" {
				it.Namespace = r.Namespace
			}
			items = append(items, it)
		}
	}

	m.queueMembership = amqCtx
	sessionPaths, peers := amqRoutes(amqCtx)
	if amqCtx != nil {
		readTime := observed["amq"]
		if readTime.IsZero() {
			readTime = in.Now
		}
		m.Project = amqCtx.Project
		for _, s := range amqCtx.Sessions {
			m.Sessions = append(m.Sessions, s.Name)
			if s.Close != nil && s.Close.Outcome == "already_closed" && s.Close.Binding == "absent" &&
				(hasLiveSessionSeat(roster, in.Config, s.Name, readTime, s.Close.ClosedAt) || !hasLaunchEvidence(s, amqCtx.Conversations)) {
				continue
			}
			if s.Close != nil || s.Reboot != nil {
				// Path is private routing state in the AMQ source context.
				s.Path = ""
				m.LaunchSessions = append(m.LaunchSessions, s)
			}
		}
		for _, gate := range amqCtx.Gates {
			gate.OldestAgeSeconds = ageFromTime(in.Now, gate.OldestAt, gate.OldestAgeSeconds)
			m.Gates = append(m.Gates, gate)
		}
		m.Conversations = amqCtx.Conversations
	}
	if amqStatus != StatusOK && len(roster) == 0 {
		m.RosterNote = "AMQ unavailable: roster, liveness, and agent mapping not shown"
		if amqDetail != "" {
			m.RosterNote += " (" + amqDetail + ")"
		}
	}

	// An agent named only by handle maps to a session when exactly one
	// session of the project has that mailbox.
	handleSessions := map[string][]string{}
	for _, e := range roster {
		handleSessions[e.Handle] = append(handleSessions[e.Handle], e.Session)
	}
	mapSession := func(o Owner) Owner {
		if o.Kind == OwnerAgent && o.Session == "" && len(handleSessions[o.Handle]) == 1 {
			o.Session = handleSessions[o.Handle][0]
		}
		return o
	}
	for i := range items {
		items[i].Owner = mapSession(items[i].Owner)
		for j := range items[i].WaitsOn {
			items[i].WaitsOn[j] = mapSession(items[i].WaitsOn[j])
		}
	}

	items = ResolveMentions(items, in.Known)
	threadSize := map[Ref]int{}
	for _, it := range items {
		if it.Thread != nil {
			threadSize[*it.Thread]++
		}
	}

	byColumn := map[Column][]Card{}
	for _, g := range Link(items) {
		col, idx := Place(g.items)
		if col == ColumnHidden {
			continue
		}
		c := buildCard(g, col, idx, in, observed, threadSize, sessionPaths, peers)
		c.current = true
		byColumn[col] = append(byColumn[col], c)
	}

	for _, col := range Columns {
		cards := byColumn[col]
		sortCards(col, cards)
		cv := ColumnView{ID: col, Title: col.Title(), Cards: cards}
		if cv.Cards == nil {
			cv.Cards = []Card{}
			cv.Empty = emptyText(col, in.Results)
		}
		m.Columns = append(m.Columns, cv)
	}

	m.Roster = buildRoster(amqCtx, roster, items, in.Config, in.Now)
	m.Next = selectNext(m.Columns)
	m.SeenTasks = map[string]bool{}
	buildInbox(&m, Snapshot{}, nil, sessionPaths, peers, in.Config, in.Now, decidedWindow(in.Config), projectIdentityCache{})
	// Flow stages every current card, so a model built directly (tests, the
	// acquire path) carries the same staged cards the publish path projects.
	// The publish path strips forge items before Build and stages again in
	// Project, which replaces this one.
	buildFlow(&m, nil, in, observed)
	attachCardReviewVerdicts(&m)
	return m
}

// amqRoutes are the session roots and .amqrc peer projects used to build
// commands. Public commands expose only named routes, never absolute roots.
func amqRoutes(amqCtx *AMQContext) (map[string]string, map[string]bool) {
	sessionPaths := map[string]string{}
	peers := map[string]bool{}
	if amqCtx != nil {
		// The empty key is the base root, not an absent session.
		if amqCtx.BaseRoot != "" {
			sessionPaths[""] = amqCtx.BaseRoot
		}
		for _, s := range amqCtx.Sessions {
			sessionPaths[s.Name] = s.Path
		}
		for _, p := range amqCtx.Peers {
			peers[p] = true
		}
	}
	return sessionPaths, peers
}

func buildCard(g group, col Column, idx int, in Input, observed map[string]time.Time, threadSize map[Ref]int, sessionPaths map[string]string, peers map[string]bool) Card {
	placing := g.items[idx]
	c := Card{
		ID:               placing.Ref.String(),
		Column:           col,
		Reason:           placing.Reason,
		ReasonSource:     placing.Source,
		SourceObservedAt: observed[placing.Source],
		Requester:        placing.Requester,
		WaitsOn:          placing.WaitsOn,
		Items:            g.items,
		Related:          g.tokens(in.Known, threadSize),
		Contested:        g.contested,
		Marks:            []string{},
		Actions:          []Action{},
	}
	if c.WaitsOn == nil {
		c.WaitsOn = []Owner{}
	}
	if c.Related == nil {
		c.Related = []Token{}
	}
	titleRank := 99
	var newest time.Time
	owners := map[Owner]bool{}
	inferred := false
	for _, it := range g.items {
		c.Refs = append(c.Refs, it.Ref)
		rank, ok := titlePriority[it.Source]
		if !ok {
			rank = len(titlePriority)
		}
		if it.Title != "" && rank < titleRank {
			c.Title, titleRank = it.Title, rank
		}
		if it.UpdatedAt.After(newest) {
			newest = it.UpdatedAt
		}
		for _, e := range it.Evidence {
			if e.At.After(newest) {
				newest = e.At
			}
		}
		if it.Owner.Kind != OwnerNone && it.Structural && !owners[it.Owner] {
			owners[it.Owner] = true
			c.Owners = append(c.Owners, it.Owner)
		}
		if !it.Structural {
			inferred = true
		}
	}
	if c.Owners == nil {
		c.Owners = []Owner{}
	}
	c.UpdatedAt = newest
	if col == ColumnInFlight && !newest.IsZero() && in.Now.Sub(newest) > in.Config.StaleAfter {
		c.stale = true
		c.Marks = append(c.Marks, "stale")
	}
	if inferred {
		c.Marks = append(c.Marks, "inferred (owner)")
	}
	if len(c.Owners) > 1 {
		c.Marks = append(c.Marks, "owners disagree")
	}
	// A tracker assignee the roster cannot resolve is worth a mark; a forge
	// author no identity maps is a contributor, a person on every face.
	for _, it := range g.items {
		if it.Owner.Kind == OwnerUnmapped {
			c.Marks = append(c.Marks, "assignee not mapped: "+it.Owner.Display)
		}
	}
	c.Summary = cardSummary(g.items)
	database, databaseOK := projectBeadDatabase(in.Results)
	actions, actionProblem := cardActions(g.items, col, in.Known, sessionPaths, peers, database, databaseOK)
	c.Actions = actions
	if actionProblem != "" {
		c.Marks = append(c.Marks, actionProblem)
	}
	return c
}

// cardSummary is the one sentence of the first item that carries summary
// prose; items are in authority order. A bead's own "In plain words:"
// sentence wins over the generic cut: it is the line the owner wrote for
// the card. A cut that is not a full sentence is no summary.
func cardSummary(items []Item) string {
	for _, it := range items {
		if it.BeadCards != nil && it.BeadCards.PlainLine != "" {
			return it.BeadCards.PlainLine
		}
	}
	for _, it := range items {
		for _, e := range it.Evidence {
			if e.Field == FieldSummary {
				if s := Sentence(e.Text); fullSentence(s) {
					return s
				}
			}
		}
	}
	return ""
}

// fullSentence reports a cut that says something by itself. A label has
// fewer than three words, a colon at the end introduces a list and one at
// the start is an emoji code, a sentence can only name another item, and a
// cut can end inside a bracket.
func fullSentence(s string) bool {
	return strings.Count(s, "(") <= strings.Count(s, ")") && len(strings.Fields(s)) >= 3 && strings.Trim(s, ":") == s && !refSentence.MatchString(s)
}

// cardSentence is a card's sentence as a face prints it. The stored
// summary keeps the case and the markup of its source.
func cardSentence(c Card) string {
	return sentenceCase(strings.ReplaceAll(clean(c.Summary), "`", ""))
}

// cardHeadline is what a card is called, and its title when the headline is
// a sentence that says something else. A card of pull requests alone goes by
// its title: the body of a pull request is written for its reviewer.
func cardHeadline(c Card) (headline, title string) {
	title, headline = plainTitle(c.Title), cardSentence(c)
	pullsOnly := !slices.ContainsFunc(c.Items, func(it Item) bool { return ForgeType(it) != ForgePullRequest })
	switch {
	case headline == "" || title != "" && pullsOnly:
		return title, ""
	case strings.EqualFold(strings.TrimSuffix(headline, "."), title):
		return headline, ""
	}
	return headline, title
}

// plainTitle is a title without its conventional-commit prefix. When one
// word is left, the scope says what it is about: "chore(release): v1.2.0"
// is "Release v1.2.0".
func plainTitle(title string) string {
	title = strings.ReplaceAll(cleanTitle(clean(title)), "`", "")
	head, rest := commitPrefix(title)
	if _, scope, ok := strings.Cut(strings.TrimRight(head, ")!"), "("); ok && !strings.Contains(rest, " ") {
		rest = scope + " " + rest
	}
	return sentenceCase(rest)
}

// maxActions is the most copy commands a card offers.
const maxActions = 3

func cardActions(items []Item, col Column, known map[string]string, sessionPaths map[string]string, peers map[string]bool, database string, databaseOK bool) ([]Action, string) {
	out := []Action{}
	actionProblem := ""
	add := func(a Action, ok bool) {
		if ok && len(out) < maxActions {
			out = append(out, a)
		}
	}
	for _, it := range items {
		o := it.Obligation
		if o == nil {
			continue
		}
		if it.Owner.Kind == OwnerHuman {
			actions, _, _ := AnswerActions(o, peers, sessionPaths[o.OwnerSession])
			for _, a := range actions {
				add(a, true)
			}
		}
		add(ShowThread(sessionPaths[o.OwnerSession], o.OwnerSession, o.Thread))
		if it.Owner.Kind == OwnerAgent && it.Owner.Session != "" {
			add(MessageAgent(sessionPaths[""], it.Owner.Session, it.Owner.Handle))
		}
	}
	for _, it := range items {
		if it.Ref.Kind == RefForge && ForgeType(it) == ForgePullRequest {
			add(OpenPR(it.Ref))
		}
	}
	for _, it := range items {
		if it.Ref.Kind != RefBead {
			continue
		}
		if !databaseOK || !validBeadDatabase(it, database) {
			actionProblem = beadDatabaseActionRefused
			continue
		}
		add(ShowBeadProject(sessionPaths[""], "", it, database, known))
		if col == ColumnUnclaimed && it.State == StateOpenUnowned && (it.Owner.Kind == OwnerNone || it.Owner.Kind == "") {
			add(ClaimBeadProject(sessionPaths[""], "", it, database, known))
		}
	}
	return out, actionProblem
}

func sortCards(col Column, cards []Card) {
	sort.SliceStable(cards, func(i, j int) bool {
		a, b := cards[i], cards[j]
		if col != ColumnWaiting && a.stale != b.stale {
			return a.stale
		}
		as, bs := a.Reason.Since, b.Reason.Since
		if as.IsZero() != bs.IsZero() {
			return !as.IsZero()
		}
		if !as.Equal(bs) {
			return as.Before(bs)
		}
		return a.ID < b.ID
	})
}

var emptyTeach = map[Column]string{
	ColumnWaiting:   "Nothing waits on you. Requests sent to user appear here.",
	ColumnInFlight:  "No work is marked in progress. This is tracker state, not proof of a running worker.",
	ColumnBlocked:   "Nothing blocked.",
	ColumnUnclaimed: "No queued work.",
	ColumnRequests:  "No requested tasks.",
}

// emptyText says "nothing" only when every source that feeds the column read
// completely; otherwise it names what was not assessed.
func emptyText(col Column, results []NamedResult) string {
	var gaps, scopes []string
	for _, nr := range results {
		r := nr.Result
		if !feeds(r.Feeds, col) && (r.Status != StatusUnavailable || len(r.Feeds) != 0) {
			continue
		}
		if r.Coverage.Scope != "" {
			scopes = append(scopes, nr.Name+" "+r.Coverage.Scope)
		}
		// A degraded source names itself here; its error detail stays in
		// the source strip. Its coverage gap is a separate fact and shows
		// whether or not the source also degraded.
		if r.Status == StatusDegraded || r.Status == StatusUnavailable {
			gaps = append(gaps, nr.Name+" "+string(r.Status)+" (see sources)")
		}
		if (r.Status == StatusOK || r.Status == StatusDegraded) && r.Coverage.Partial() {
			detail := r.Coverage.Detail
			if detail == "" {
				detail = "partial"
			}
			gaps = append(gaps, nr.Name+": "+detail)
		}
	}
	read := ""
	if len(scopes) > 0 {
		read = " Read: " + strings.Join(scopes, "; ") + "."
	}
	if len(gaps) == 0 {
		return strings.TrimSpace(emptyTeach[col] + read)
	}
	return "No items found." + read + " Not assessed: " + strings.Join(gaps, "; ") + "."
}

func feeds(cols []Column, col Column) bool {
	for _, c := range cols {
		if c == col {
			return true
		}
	}
	return false
}

func buildRoster(ctx *AMQContext, roster []RosterEntry, items []Item, cfg Config, now time.Time) []RosterSession {
	out := []RosterSession{}
	if ctx == nil {
		return out
	}
	readyRecords := map[[2]string]Conversation{}
	for _, c := range ctx.Conversations {
		if (c.State == "ready" || c.State == "revoked") && c.ID != "" {
			readyRecords[[2]string{c.Session, c.Handle}] = c
		}
	}
	owes := map[[2]string]int{}
	for _, it := range items {
		if it.Obligation != nil && it.Owner.Handle != "" {
			owes[[2]string{it.Owner.Session, it.Owner.Handle}]++
		}
	}
	for _, s := range ctx.Sessions {
		rs := RosterSession{Session: s.Name, Agents: []RosterAgent{}, Quiet: []RosterAgent{}}
		for _, e := range roster {
			if e.Session != s.Name {
				continue
			}
			e.OldestUnreadAgeSeconds = ageFromTime(now, e.OldestUnreadAt, e.OldestUnreadAgeSeconds)
			e.OldestEligibleUnreadAgeSeconds = ageFromTime(now, e.OldestEligibleUnreadAt, e.OldestEligibleUnreadAgeSeconds)
			e.PresenceAgeSeconds = ageFromTime(now, e.PresenceAt, e.PresenceAgeSeconds)
			if e.Dialog != nil {
				dialog := *e.Dialog
				dialog.AgeSeconds = ageFromTime(now, deadlineTime(dialog.OpenedAt), dialog.AgeSeconds)
				e.Dialog = &dialog
			}
			key := [2]string{e.Session, e.Handle}
			a := RosterAgent{RosterEntry: e, Obligations: owes[key]}
			if c, ok := readyRecords[key]; ok {
				a.HasReadyRecord, a.ReadyProvider, a.ReadySessionID = true, c.Provider, c.ID
			}
			notifierLive, recentPresence := false, false
			if !e.Human {
				notifierLive = e.PresenceSource == "notifier_live"
				recentPresence = e.PresenceStatus != "" && e.PresenceStatus != "unknown" && e.PresenceAgeSeconds < cfg.LivenessWindow.Seconds()
				a.Liveness = "quiet"
				if notifierLive {
					a.Liveness = "live"
				} else if recentPresence {
					a.Liveness = "recent"
				}
				if e.ValidHandle {
					if act, ok := MessageAgent(ctx.BaseRoot, e.Session, e.Handle); ok {
						a.Action = &act
					}
				}
			}
			if notifierLive || recentPresence || e.UnreadCount > 0 || e.DLQCount > 0 || e.CountError != "" || a.Obligations > 0 || !e.ValidHandle || dialogHoldsSeat(e.Dialog) {
				rs.Agents = append(rs.Agents, a)
			} else {
				rs.Quiet = append(rs.Quiet, a)
			}
		}
		rank := func(state string) int {
			switch state {
			case "live":
				return 0
			case "recent":
				return 1
			default:
				return 2
			}
		}
		sort.SliceStable(rs.Agents, func(i, j int) bool {
			if li, lj := rank(rs.Agents[i].Liveness), rank(rs.Agents[j].Liveness); li != lj {
				return li < lj
			}
			return rs.Agents[i].Handle < rs.Agents[j].Handle
		})
		out = append(out, rs)
	}
	return out
}
