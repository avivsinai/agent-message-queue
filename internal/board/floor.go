package board

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

// StationState is a seat's state on the Floor. The board cannot see a
// process, so no state says a worker runs, and only Off says one has stopped,
// when doctor proves that the process of a managed seat has ended. Each state
// names the evidence it rests on, and missing evidence is Unknown.
type StationState string

const (
	StationModelError  StationState = boardcontract.StationModelError
	StationLimit       StationState = boardcontract.StationLimit
	StationStalled     StationState = boardcontract.StationStalled
	StationWorking     StationState = "working"
	StationQuiet       StationState = "quiet"
	StationNotMeasured StationState = "not_measured"
	StationOff         StationState = boardcontract.StationOff
	StationUnknown     StationState = boardcontract.StationUnknown
	// StationDialog is a seat whose terminal shows a prompt a person must
	// answer: the owner acts, so it sorts with the alarms.
	StationDialog StationState = boardcontract.StationDialog
	// StationDialogMay is a seat whose terminal holds an older prompt
	// marker that was never proven closed: a may, not a fact, so it reads
	// in the neutral tone and never blocks.
	StationDialogMay StationState = "may_wait_on_prompt"
	// stationDormant folds a mailbox into the dormant count; it is never a
	// station's state.
	stationDormant StationState = "dormant"
)

// StationStates is the Floor's order: the rule order of the state table.
// The rule order, first match wins. The confirmed prompt is the first
// row: a seat whose terminal shows a prompt is not read by any later
// rule. The may wait is the last row of all: it replaces only the states
// that say the seat reads nothing (Off, Not measured, Quiet, Unknown);
// a Limit reached, a Stalled or a Working seat keeps its state and the
// may note stays in its plate notes.
var StationStates = []StationState{StationDialog, StationModelError, StationLimit, StationStalled, StationWorking, StationOff, StationNotMeasured, StationQuiet, StationDialogMay, StationUnknown}

// Title is the state word.
func (s StationState) Title() string {
	switch s {
	case StationDialog:
		return "Waits on a prompt"
	case StationDialogMay:
		return "May wait on a prompt"
	case StationModelError:
		return "Stopped: model error"
	case StationLimit:
		return "Limit reached"
	case StationStalled:
		return "Stalled"
	case StationWorking:
		return "Working"
	case StationQuiet:
		return "Quiet"
	case StationNotMeasured:
		return "Not measured"
	case StationOff:
		return "Off"
	case StationUnknown:
		return "Unknown"
	}
	return ""
}

// Glyph is the state's shape, shown beside its word.
func (s StationState) Glyph() string {
	switch s {
	case StationDialog:
		return "◆"
	case StationDialogMay:
		return "◇"
	case StationLimit:
		return "■"
	case StationModelError, StationStalled:
		return "▲"
	case StationWorking:
		return "●"
	case StationQuiet:
		return "○"
	case StationOff:
		return "–"
	}
	return "?"
}

// Station is one agent seat: a mailbox of a session with recent evidence.
type Station struct {
	Session  string       `json:"session"`
	Handle   string       `json:"handle"`
	Harness  string       `json:"harness,omitempty"`
	Role     string       `json:"role,omitempty"`
	State    StationState `json:"state"`
	StateWhy string       `json:"state_why"`
	// Now names the current cards the handle owns, most advanced stage
	// first.
	Now []string `json:"now"`
	// NotCounted names assigned tracker items excluded from the seat's
	// current workload and explains each exclusion.
	NotCounted []string `json:"not_counted,omitempty"`
	// HandleSessions records how many sessions have a card owner's handle
	// when the card names no session. It keeps the shared-handle routing
	// fact; the card itself belongs only to the most recently active seat.
	HandleSessions int `json:"handle_sessions,omitempty"`
	// sessionlessWork keeps an unassigned handle-only card visible in the
	// Teams words without making it the seat's current work.
	sessionlessWork bool
	// Says is the agent's presence note and Status its free-text presence
	// status: self-reports, quoted, never facts. The published station
	// keeps the seat's own text whatever its age; what the plate shows and
	// when it hides it are page decisions (summarizeStation).
	Says             string                 `json:"says,omitempty"`
	Status           string                 `json:"status,omitempty"`
	HookActivity     *presence.HookActivity `json:"hook_activity,omitempty"`
	DoorbellDelivery *DoorbellDelivery      `json:"doorbell_delivery,omitempty"`
	Doorbell         *SeatDoorbell          `json:"doorbell,omitempty"`
	// StatusAgeSeconds is how long ago the status was set, dated from
	// when AMQ was read; absent when the record carries no age.
	StatusAgeSeconds float64 `json:"status_age_seconds,omitempty"`
	// olderStatus and olderSays are the page's Older-notes material: a
	// status or note past the freshness window, or one whose record
	// carries no time for its text. They are page decisions and never
	// appear in --json; the published keys above keep the seat's own
	// text.
	olderStatus string
	olderSays   string
	Counted     bool   `json:"counted"`
	CountError  string `json:"count_error,omitempty"`
	Unread      int    `json:"unread"`
	// OldestUnreadAgeSeconds is the oldest unread message's age at the
	// projection time, dated from when AMQ was read.
	OldestUnreadAgeSeconds float64 `json:"oldest_unread_age_seconds,omitempty"`
	// Eligible, Passive and OldestEligibleUnreadAgeSeconds split the seat's
	// unread by the wake rule (only eligible mail may start a turn),
	// projected the same way. The stall trigger and the stall text read
	// these; Unread stays the total for the chip pool.
	Eligible                       int     `json:"eligible"`
	Passive                        int     `json:"passive"`
	OldestEligibleUnreadAgeSeconds float64 `json:"oldest_eligible_unread_age_seconds,omitempty"`
	// LastActivity is the newest activity fact of any kind, LastSentAt and
	// LastReadAt included; ActivitySource names it.
	LastActivity   time.Time `json:"last_activity,omitzero"`
	ActivitySource string    `json:"activity_source,omitempty"`
	// WorkActivity is the newest usage record: the one evidence the seat
	// works. Sent and read mail show only that the seat attends its
	// mailbox. WorkMeasured is false when the board has no work-evidence
	// source for the seat at all: its harness has no usage reader, or no
	// record maps a read home's sessions to it. WorkWhyMissing then names
	// why, and WorkDetail the configuration that adds a source.
	WorkActivity   time.Time `json:"work_activity,omitzero"`
	WorkMeasured   bool      `json:"work_measured"`
	WorkWhyMissing string    `json:"work_why_missing,omitempty"`
	WorkDetail     string    `json:"work_detail,omitempty"`
	// EvidenceAt is the newest usage, sent-mail or read-receipt fact.
	// Presence is never on it: presence dates when the seat was started,
	// not work. The ready-work alarm reads it. The Off rule reads every
	// fact of any kind, the start included; see newStation.
	EvidenceAt time.Time `json:"evidence_at,omitzero"`
	// StartedAt is when the seat was started or attached, from its
	// identity record's observed time; a fact, though not work, and never
	// refreshed by a wake. Zero when no record exists.
	StartedAt time.Time   `json:"started_at,omitzero"`
	Wake      StationWake `json:"wake"`
	// Limit is the account's reached limit while its reset is ahead. When
	// the seat, or any session of the account, was active after the limit
	// was read, LimitNote says so and the state comes from the other rules.
	Limit     *usage.Limit `json:"limit,omitempty"`
	LimitNote string       `json:"limit_note,omitempty"`
	Spend5h   *Usage       `json:"spend_5h,omitempty"`
	// Dialog is the seat's measured prompt state from doctor --ops (the
	// RosterEntry's dialog object), dated by the marker's own opened_at. It
	// drives the Waits-on-a-prompt state, which outranks the other state
	// rules: a seat held at a prompt is not stalled, whatever its mail says.
	Dialog *SeatDialog `json:"dialog,omitempty"`
	// DialogMay is the may-wait note of an unconfirmed prompt marker: a
	// state that was not proven closed. The plate shows it in its notes
	// only when another state rule won; the may_wait_on_prompt state reads
	// it when nothing else applies.
	DialogMay string `json:"dialog_may,omitempty"`
	// ModelStop holds the exact stopped assistant event and its retry class.
	ModelStop ModelStop `json:"model_stop,omitzero"`

	// lastSentAt, lastReadAt and eligibleArrived keep direct mail and the
	// oldest wake-eligible unread timestamps for silence checks, outside JSON.
	lastSentAt      time.Time
	lastReadAt      time.Time
	eligibleArrived time.Time
}

// publicHookActivity keeps the public activity time and state without
// provider-owned hook identity. The caller retains its private source evidence.
func publicHookActivity(activity *presence.HookActivity) *presence.HookActivity {
	if activity == nil {
		return nil
	}
	out := *activity
	out.SessionID = ""
	out.SourceGeneration = ""
	return &out
}

// MarshalJSON retains native session IDs in memory for retry and evidence,
// while publishing only their derived state, class and human-readable detail.
func (s Station) MarshalJSON() ([]byte, error) {
	s.ModelStop.SessionID = ""
	s.ModelStop.Model = ""
	s.HookActivity = publicHookActivity(s.HookActivity)
	type publicStation Station
	return json.Marshal(publicStation(s))
}

// SeatDialog is one seat's waiting prompt, as doctor --ops dated it.
type SeatDialog struct {
	// State is open or unconfirmed; nil Station.Dialog or any other value
	// means the dialog was not measured.
	State string `json:"state"`
	// OpenedAt is the waiting prompt marker's own opened_at (the instant
	// the prompt showed), parsed from the doctor object; zero when the
	// marker names none.
	OpenedAt time.Time `json:"opened_at,omitzero"`
	// What names the tool or prompt kind; empty when the marker names
	// none. No marker carries command text.
	What string `json:"what,omitempty"`
	// PromptID carries the shared lowercase RFC 4122 UUID prompt_id when known.
	PromptID string `json:"prompt_id,omitempty"`
	// SelfReviewStalled is RosterDialog.SelfReviewStalled.
	SelfReviewStalled bool `json:"self_review_stalled,omitempty"`
}

// StationWake is the seat's wake as presence and doctor report it.
type StationWake struct {
	Live     bool   `json:"live"`
	Mode     string `json:"mode,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Parked   bool   `json:"doorbell_parked,omitempty"`
	PiBridge string `json:"pi_bridge,omitempty"`
}

func (w StationWake) line(reason string) string {
	line := "no wake"
	if w.Live {
		line = "wake live"
		if w.Mode != "" {
			line += " (" + clean(w.Mode) + ")"
		}
	}
	if w.Parked {
		line += " · doorbell parked"
	}
	if w.PiBridge == "unloaded" {
		line += " · bridge not loaded"
	}
	if reason = clean(reason); reason != "" {
		line += ": " + reason
	}
	return line
}

// DormantMailboxes counts one session's mailboxes with no recent evidence.
type DormantMailboxes struct {
	Session string `json:"session"`
	Count   int    `json:"count"`
}

// nowStages are the stages a seat's current work is listed from, most
// advanced first.
var nowStages = map[Stage]int{StageInProgress: 0, StageInReview: 1, StageReady: 2, StageBlocked: 3}

const sessionlessOwnerActiveFor = 24 * time.Hour

// seatWorkRank is a card's rank among a seat's current work, and whether it
// is seat work at all. A Ready card that waits for the owner is the owner's
// to act on: no seat can begin it.
func seatWorkRank(c Card) (int, bool) {
	if c.Stage == StageReady && slices.Contains(c.Flags, FlagNeedsYou) {
		return 0, false
	}
	rank, ok := nowStages[c.Stage]
	return rank, ok
}

// buildFloor makes one station per seat with recent evidence and folds every
// other agent mailbox into a per-session dormant count. It reads the roster
// with its usage attached and the placed Flow cards; observed is when the
// AMQ source read presence. notifier is the handle floor notices are sent
// from; it is not a seat, because its own sent mail is alarm traffic.
func buildFloor(m *Model, observed time.Time, cfg Config, now time.Time, notifier string) {
	m.Stations, m.Dormant = []Station{}, []DormantMailboxes{}
	type owned struct {
		id    string
		rank  int
		since time.Time
	}
	bySeat := map[[2]string][]owned{}
	byHandle := map[string][]owned{}
	excluded := map[string][]string{}
	for _, col := range m.Columns {
		for _, c := range col.Cards {
			var excludedHandles []string
			for _, item := range c.Items {
				if _, reason := trackerItemCounts(item, item.Owner.Handle); reason != "" {
					handle := item.Owner.Handle
					excludedHandles = append(excludedHandles, handle)
					excluded[handle] = append(excluded[handle], item.Ref.ID+" ("+reason+")")
				}
			}
			rank, ok := seatWorkRank(c)
			if !ok {
				continue
			}
			for _, o := range c.Owners {
				if o.Kind != OwnerAgent || o.Handle == "" || slices.Contains(excludedHandles, o.Handle) {
					continue
				}
				w := owned{c.ID, rank, c.StageSince}
				if o.Session != "" {
					bySeat[[2]string{o.Session, o.Handle}] = append(bySeat[[2]string{o.Session, o.Handle}], w)
				} else {
					byHandle[o.Handle] = append(byHandle[o.Handle], w)
				}
			}
		}
	}
	openObligation := map[[2]string]bool{}
	for _, ask := range m.openWork {
		if ask.Owner.Project == "" && ask.Owner.Handle != "" {
			openObligation[[2]string{ask.Owner.Session, ask.Owner.Handle}] = true
		}
	}
	for _, ask := range m.Asks {
		if ask.isOpenAgentWork() && ask.Owner.Project == "" && ask.Owner.Handle != "" {
			openObligation[[2]string{ask.Owner.Session, ask.Owner.Handle}] = true
		}
	}
	handleSessions := map[string]int{}
	type latestHandleOwner struct {
		key  [2]string
		at   time.Time
		tied bool
	}
	latestOwners := map[string]latestHandleOwner{}
	for _, rs := range m.Roster {
		for _, a := range append(append([]RosterAgent{}, rs.Agents...), rs.Quiet...) {
			handleSessions[a.Handle]++
			if a.Human || len(byHandle[a.Handle]) == 0 {
				continue
			}
			at, _, _, _ := lastActivity(a, observed)
			if at.IsZero() || now.Sub(at) > sessionlessOwnerActiveFor {
				continue
			}
			key := [2]string{a.Session, a.Handle}
			current, ok := latestOwners[a.Handle]
			switch {
			case !ok || at.After(current.at):
				latestOwners[a.Handle] = latestHandleOwner{key: key, at: at}
			case at.Equal(current.at) && key != current.key:
				current.tied = true
				latestOwners[a.Handle] = current
			}
		}
	}
	for _, rs := range m.Roster {
		var stations []Station
		dormant := 0
		for _, a := range append(append([]RosterAgent{}, rs.Agents...), rs.Quiet...) {
			if a.Human {
				continue
			}
			key := [2]string{a.Session, a.Handle}
			work := append([]owned{}, bySeat[key]...)
			ownsWork := len(work) > 0 || openObligation[key]
			if shared := byHandle[a.Handle]; len(shared) > 0 {
				// Without a session, only the one most recently active seat can
				// own the card. No recent seat, or a tie, admits no seat.
				owner, ok := latestOwners[a.Handle]
				if ok && !owner.tied && owner.key == key {
					work = append(work, shared...)
					ownsWork = true
				}
			}
			// The notifier handle stays on the Floor when it is a seat by
			// evidence: it owns a card, has usage, a live wake, or unread
			// mail. Only an observer that is no seat anywhere folds out.
			if notifier != "" && a.Handle == notifier && !ownsWork && len(a.Usage) == 0 && a.PresenceSource != "notifier_live" && a.UnreadCount == 0 && (a.Doorbell == nil || a.Doorbell.State != "no_wake") {
				continue
			}
			sort.SliceStable(work, func(i, j int) bool {
				if work[i].rank != work[j].rank {
					return work[i].rank < work[j].rank
				}
				if !work[i].since.Equal(work[j].since) {
					return work[i].since.Before(work[j].since)
				}
				return work[i].id < work[j].id
			})
			st := newStation(m, a, ownsWork, observed, cfg, now)
			if st.State == stationDormant {
				dormant++
				continue
			}
			st.sessionlessWork = len(byHandle[a.Handle]) > 0
			st.NotCounted = excluded[a.Handle]
			slices.Sort(st.NotCounted)
			for _, w := range work {
				st.Now = append(st.Now, w.id)
			}
			if len(byHandle[a.Handle]) > 0 && handleSessions[a.Handle] > 1 {
				st.HandleSessions = handleSessions[a.Handle]
			}
			stations = append(stations, st)
		}
		rank := map[StationState]int{}
		for i, s := range StationStates {
			rank[s] = i
		}
		sort.SliceStable(stations, func(i, j int) bool {
			if ri, rj := rank[stations[i].State], rank[stations[j].State]; ri != rj {
				return ri < rj
			}
			return stations[i].Handle < stations[j].Handle
		})
		m.Stations = append(m.Stations, stations...)
		if dormant > 0 {
			m.Dormant = append(m.Dormant, DormantMailboxes{Session: rs.Session, Count: dormant})
		}
	}
}

// olderStatus is a Status for the page's Older notes. The presence record
// has no set time for the status text (its last-seen time is refreshed by
// every wake Touch), so the plate never shows it: the side sheet keeps it
// under Older notes, set at an unknown time.
func olderStatus(status string) string {
	switch status {
	case "", "active", "idle", "unknown":
		return ""
	}
	return status + " (set at an unknown time)"
}

// newStation applies the seat table to one mailbox. Dormancy folds seats
// with no current evidence out of the Floor. A confirmed prompt or a proven
// process end returns before the ordinary model, limit, mail, and work rows.
// Process-gone evidence is ignored when newer activity proves a hand restart.
// The remaining rows distinguish Stalled, Working, Unknown, Off, Not measured,
// and Quiet; an unconfirmed prompt can qualify the states that read no seat
// activity. ownsWork names current cards for the seat, and observed dates the
// mailbox ages at the AMQ read.
func newStation(m *Model, a RosterAgent, ownsWork bool, observed time.Time, cfg Config, now time.Time) Station {
	// Legacy snapshots and hand-built entries may lack the split;
	// splitUnread normalizes them at the projection boundary so the stall
	// rule has a real eligible count and age, matching the live doctor read.
	eligibleCount, passiveCount, oldestEligibleAge, _ := a.splitUnread()
	st := Station{
		Session: a.Session, Handle: a.Handle, Harness: a.Harness, Role: a.Role, Now: []string{},
		Says: modelPresenceNote(a, now, cfg), Counted: a.Counted, CountError: a.CountError,
		Unread: a.UnreadCount, Eligible: eligibleCount, Passive: passiveCount,
		Wake:      StationWake{Live: a.PresenceSource == "notifier_live", Mode: a.NotifierMode, Reason: a.NotifierReason, Parked: a.DoorbellParked, PiBridge: a.PiBridge},
		Doorbell:  a.Doorbell,
		ModelStop: a.modelStop,
	}
	// The published station keeps the seat's own status and note whatever
	// their age (P1-A). What the plate hides past the freshness window,
	// the side sheet keeps under Older notes; that is a page decision and
	// never enters --json.
	switch a.PresenceStatus {
	case "", "active", "idle", "unknown":
	default:
		st.Status = a.PresenceStatus
		if !observed.IsZero() {
			st.StatusAgeSeconds = ageFromTime(now, a.PresenceAt, a.PresenceAgeSeconds)
		}
	}
	st.HookActivity = a.HookActivity
	st.DoorbellDelivery = projectDoorbellDelivery(a.DoorbellDelivery, now)
	st.olderStatus = olderStatus(a.PresenceStatus)
	st.olderSays = olderNote(a.Note, a.NoteAt, now, FreshnessWindow(cfg))
	if st.olderSays != "" {
		st.Says = ""
	}
	workAt, workSrc, workOnly, workWhy := lastActivity(a, observed)
	st.LastActivity, st.ActivitySource, st.WorkActivity = workAt, workSrc, workOnly
	st.WorkMeasured, st.WorkWhyMissing = workWhy == "", workWhy
	st.EvidenceAt = newestEvidence(a)
	st.StartedAt = a.StartedAt
	st.lastSentAt = a.LastSentAt
	st.lastReadAt = a.LastReadAt
	for i := range a.Usage {
		if a.Usage[i].Window == usage.Window5h {
			u := a.Usage[i]
			st.Spend5h = &u
		}
	}
	last := st.LastActivity
	known := !last.IsZero()
	recent := known && now.Sub(last) < cfg.LivenessWindow
	staleActivity := known && now.Sub(last) > cfg.StaleAfter
	// The dialog is dated by the marker's own opened_at, as parsed and
	// never derived from a read time: the incident key and the item's age
	// come from the marker, so one prompt syncs once, not once per read.
	// A seat with a dialog on record is never folded out as dormant: an
	// open or unconfirmed prompt is a station by itself.
	if a.Dialog != nil {
		d := &SeatDialog{State: a.Dialog.State, What: a.Dialog.What, PromptID: a.Dialog.PromptID, SelfReviewStalled: a.Dialog.SelfReviewStalled}
		if a.Dialog.OpenedAt != "" {
			if t, err := time.Parse(time.RFC3339, a.Dialog.OpenedAt); err == nil {
				d.OpenedAt = t
			}
		}
		st.Dialog = d
		if a.RetainedDialog {
			d.State = "unconfirmed"
		}
		if d.State == "open" {
			// The table's first row: a confirmed prompt outranks every
			// other state rule.
			st.State = StationDialog
			why := "its terminal shows a prompt" + dialogguard.Bracket(d.What)
			if !d.OpenedAt.IsZero() {
				why += ", opened " + age(now.Sub(d.OpenedAt)) + " ago"
			}
			st.StateWhy = why
			return st
		}
		if d.State == "unconfirmed" {
			// A may, not a fact. The note stays on the plate whatever the
			// state rules read; at the table's end the may row replaces
			// the states that say the seat reads nothing.
			st.DialogMay = "may still show a prompt" + dialogguard.Bracket(d.What)
			if !d.OpenedAt.IsZero() {
				st.DialogMay += ", opened " + age(now.Sub(d.OpenedAt)) + " ago, not confirmed"
			}
		}
	}

	// Rule 3 reads the newest usage record alone.
	workRecent := st.WorkMeasured && !st.WorkActivity.IsZero() && now.Sub(st.WorkActivity) < cfg.LivenessWindow
	// The oldest unread age was measured when AMQ was read; the mail
	// arrived then, and its age grows with the render time.
	read := observed
	if read.IsZero() {
		read = now
	}
	arrived := a.OldestUnreadAt
	if arrived.IsZero() {
		arrived = read.Add(-seconds(a.OldestUnreadAgeSeconds))
	}
	oldest := max(0, now.Sub(arrived))
	if a.UnreadCount > 0 {
		st.OldestUnreadAgeSeconds = oldest.Seconds()
	}
	// Eligible-only view: only mail that may start a turn marks a seat
	// stalled or makes it look recently attended. Passive mail never
	// appears on these paths; the chip pool still keeps the total.
	eligibleArrived := a.OldestEligibleUnreadAt
	if eligibleArrived.IsZero() {
		eligibleArrived = read.Add(-seconds(oldestEligibleAge))
	}
	oldestEligible := max(0, now.Sub(eligibleArrived))
	if eligibleCount > 0 {
		st.OldestEligibleUnreadAgeSeconds = oldestEligible.Seconds()
		st.eligibleArrived = eligibleArrived
	}
	freshMail := a.Counted && eligibleCount > 0 && oldestEligible < cfg.StaleAfter && !staleActivity
	processGone := !st.Wake.Live && a.Doorbell != nil && a.Doorbell.ProcessGone && !processGoneRebutted(a)
	if !a.ValidHandle || !processGone && !st.Wake.Live && !ownsWork && !recent && !freshMail && !dialogHoldsSeat(a.Dialog) && (a.Doorbell == nil || a.Doorbell.State != "no_wake") {
		st.State = stationDormant
		return st
	}

	// Positive launch and process evidence outranks stale limits, model
	// errors, mail, missing activity, and unconfirmed prompts. An unreadable
	// inbox stays Unknown, and activity newer than the first sighting already
	// rebutted processGone as a hand restart.
	if processGone && a.Counted {
		st.State, st.StateWhy = StationOff, "The seat's process has ended."
		return st
	}

	if a.modelError != "" {
		st.State, st.StateWhy = StationModelError, a.modelError+"; retry or pick another model in the seat"
		return st
	}

	if l := a.LimitReached; l != nil && !limitResetPassed(*l, now) {
		st.Limit = l
		seatActive := known && last.After(l.AsOf)
		if !seatActive && !a.AccountActiveAt.After(l.AsOf) {
			st.State, st.StateWhy = StationLimit, limitWhy(*l, now)
			return st
		}
		st.LimitNote = "limit reported"
		if !l.AsOf.IsZero() {
			st.LimitNote += " " + age(now.Sub(l.AsOf)) + " ago"
		}
		if seatActive {
			st.LimitNote += "; active since then"
		} else {
			st.LimitNote += "; the account was active since then"
		}
	}
	// The ordinary Off row uses every existence fact already read (usage, sent
	// mail, a read receipt, the fixed start). It precedes Stalled: unread mail
	// left for an ended process is not evidence that the process stalled.
	// Unknown still precedes Off because an unreadable inbox is not an
	// absence. A live wake keeps Stalled for a parked or unresponsive
	// process, and any fact inside the liveness window does so too.
	mayBeOff := ordinarySeatOff(a, cfg, now)
	unread := unreadLine(eligibleCount, oldestEligible, passiveCount)
	switch {
	case a.Counted && eligibleCount > 0 && oldestEligible > cfg.LivenessWindow && known && last.Before(eligibleArrived) && !mayBeOff:
		// Old actionable mail can stall a seat only while some existing
		// fact still places its process inside the liveness window.
		// Passive mail never starts a turn, so it never stalls.
		st.State, st.StateWhy = StationStalled, unread+"; last activity "+age(now.Sub(last))+" ago"
	case workRecent:
		// The newest usage record inside the liveness window is the one
		// evidence the seat works. Presence, sent mail and read mail never
		// make Working: a live wake refreshes presence, and mail only shows
		// the seat attends its mailbox.
		st.State, st.StateWhy = StationWorking, "Usage "+age(now.Sub(st.WorkActivity))+" ago."
	case !a.Counted:
		// An inbox that cannot be read is an unknown, not an absence:
		// Unknown reads before Off.
		st.State, st.StateWhy = StationUnknown, "inbox not counted"
		if a.CountError != "" {
			st.StateWhy += ": " + a.CountError
		}
	case eligibleCount > 0 && !known:
		st.State, st.StateWhy = StationUnknown, unread+"; activity not observed"
	case mayBeOff:
		// No live wake and no fact of any kind - usage, mail, the seat's
		// fixed start - inside the window, measured or not: the seat is
		// off. Stale unread does not change that fact.
		st.State, st.StateWhy = StationOff, offWhy(st, a, now)
	case !st.WorkMeasured:
		// The seat has a fact - a live wake, fresh mail, its start - but
		// no work source at all; a failed or off usage read is reason (d).
		st.State, st.StateWhy = StationNotMeasured, whyNotMeasured(st, a, now, cfg, m.UsageState, m.Usage)
	default:
		// Measured, not Working: its newest usage says when it last worked.
		st.State, st.StateWhy = StationQuiet, quietWhy(st, now, cfg)
	}
	// A may wait is the table's last row: only the states that say the
	// seat reads nothing lose to it — Off, Not measured, Quiet, Unknown —
	// never a Limit reached, a Stalled, a Working seat or a confirmed
	// prompt, and its note keeps the facts.
	switch st.State {
	case StationOff, StationNotMeasured, StationQuiet, StationUnknown:
		if st.DialogMay != "" {
			st.State, st.StateWhy = StationDialogMay, st.DialogMay
			st.DialogMay = ""
		}
	}
	return st
}

// newestEvidence is the newest fact of any kind: usage, sent mail, a read
// receipt, or the seat's fixed start time. Presence is never on it: a live
// wake refreshes the presence age, but the start does not move.
func newestEvidence(a RosterAgent) time.Time {
	at := a.LastSentAt
	if a.LastReadAt.After(at) {
		at = a.LastReadAt
	}
	if a.StartedAt.After(at) {
		at = a.StartedAt
	}
	for _, u := range a.Usage {
		if u.AsOf.After(at) {
			at = u.AsOf
		}
	}
	return at
}

// ordinarySeatOff is the Floor's ordinary Off rule, shared with Flow's
// admission of message-only work. It reads every fact with a time: usage,
// sent mail, a read receipt, or the fixed start. Presence is not evidence:
// presence dates when the seat started, and a live wake refreshes it.
func ordinarySeatOff(a RosterAgent, cfg Config, now time.Time) bool {
	if a.PresenceSource == "notifier_live" {
		return false
	}
	evidence := newestEvidence(a)
	evidenceRecent := !evidence.IsZero() && now.Sub(evidence) < cfg.LivenessWindow
	return !evidenceRecent && !startRecent(a, cfg, now)
}

// startRecent says whether the seat's fixed start time (its identity
// record's observed time, never refreshed by a wake) sits inside the
// liveness window. A start is a fact, though not work.
func startRecent(a RosterAgent, cfg Config, now time.Time) bool {
	return !a.StartedAt.IsZero() && now.Sub(a.StartedAt) < cfg.LivenessWindow
}

// quietWhy is Quiet's reason: when the seat last worked, plus the newest
// mail fact when it is newer than that, plus the seat's fixed start when
// it is the newest fact inside the window (a start is a fact, though not
// work).
func quietWhy(st Station, now time.Time, cfg Config) string {
	s := "Usage " + age(now.Sub(st.WorkActivity)) + " ago."
	if (st.ActivitySource == "sent" || st.ActivitySource == "read mail") && st.LastActivity.After(st.WorkActivity) {
		s += " " + mailFactName(st.ActivitySource) + " " + age(now.Sub(st.LastActivity)) + " ago."
	}
	if !st.StartedAt.IsZero() && st.StartedAt.After(st.WorkActivity) && now.Sub(st.StartedAt) < cfg.LivenessWindow {
		s += " Started " + age(now.Sub(st.StartedAt)) + " ago."
	}
	return s
}

// mailFactName is the mail fact's name in a reason line.
func mailFactName(source string) string {
	if source == "sent" {
		return "Sent mail"
	}
	return "Read mail"
}

// offWhy is Off's reason: no live wake and no fact of any kind inside the
// liveness window, measured or not. It names the newest fact and its kind,
// or notes the seat has none; the wording carries no work-coverage detail,
// because the Not measured states keep their own reasons.
func offWhy(st Station, a RosterAgent, now time.Time) string {
	at := st.EvidenceAt
	if at.IsZero() {
		return "No wake. Nothing seen in the last liveness window."
	}
	name := factName(st, a)
	if a.StartedAt.Equal(at) {
		name = "started"
	}
	return "No wake. Last activity: " + name + " " + age(now.Sub(at)) + " ago."
}

// factName names the evidence the Off reason cites: usage, sent mail, or a
// read receipt. The seat's start is never the newest fact here: offWhy
// named it before this ran.
func factName(st Station, a RosterAgent) string {
	if st.WorkActivity.Equal(st.EvidenceAt) && !st.WorkActivity.IsZero() {
		return "usage"
	}
	if a.LastReadAt.Equal(st.EvidenceAt) && !a.LastReadAt.IsZero() {
		return "read mail"
	}
	return "sent mail"
}

// whyNotMeasured explains why the board has no work evidence for a seat
// that is otherwise present. Evidence first, for every seat: (d) the usage
// read failed or is off in this snapshot - states follow the table, and
// the Floor's coverage notice already says the source is partial; then the
// harness decides, from the seat's own records and never from its roster
// harness name: (a) a ready AMQ record ties a native session id to this
// seat - take the provider from that record and compare the record's
// native id with the ids of the session files the usage read listed in
// the read homes; the id not listed means the file is outside every folder
// the board reads, and the id listed with no usage rows means the session
// has no rows yet; (b) no ready record and a harness with a reader; (c) no
// reader for the harness, with nothing to add. Sentence two says what is
// known: the newest mail fact, or the seat's fixed start time inside the
// liveness window, or that no mail activity was seen.
func whyNotMeasured(st Station, a RosterAgent, now time.Time, cfg Config, state string, u *UsageView) string {
	why := harnessNotMeasuredWhy(a, u)
	switch {
	case state == UsageOff:
		// The one stored word: the board configuration turns usage off.
		why = "Usage reading is off."
	case u == nil:
		// A snapshot with no usage view and usage not off: the read
		// failed before it produced anything.
		why = usageReadFailed
	}
	known := "No mail activity seen."
	if at := newestEvidence(a); !at.IsZero() {
		switch {
		case a.StartedAt.Equal(at):
			known = "Started " + age(now.Sub(at)) + " ago, no work seen yet."
		case a.LastReadAt.After(a.LastSentAt):
			known = "Read mail " + age(now.Sub(at)) + " ago."
		default:
			known = "Sent mail " + age(now.Sub(at)) + " ago."
		}
	}
	if why == "" {
		// The snapshot proves no reason for this seat; say only what the
		// mail facts say.
		return known
	}
	return why + " " + known
}

// harnessNotMeasuredWhy reads the seat's provider account in the usage
// view of the snapshot itself, never one global word: a partial Claude
// account beside a complete pi account leaves the pi seat its own reason.
func harnessNotMeasuredWhy(a RosterAgent, u *UsageView) string {
	if u == nil {
		return ""
	}
	if u.NotReadWhy != "" {
		return u.NotReadWhy
	}
	if len(u.Accounts) == 0 {
		// The read ran and produced no account at all: it failed.
		return usageReadFailed
	}
	provider := a.Harness
	id := a.ReadySessionID
	if a.HasReadyRecord && a.ReadyProvider != "" {
		provider = a.ReadyProvider
	}
	if !readersCover(provider) {
		// Reason (c) needs a name to fail on; a seat with neither a ready
		// record nor a roster name falls to (b) with no folder to name.
		if provider == "other" {
			return "Unrecognized executable ('other') with no ready session record; load a harness bridge or launch through a known adapter to measure usage."
		}
		if provider != "" {
			return "The board has no usage reader for this harness."
		}
		return "No session of this seat was found in the folders the board reads."
	}
	// Every account of the seat's provider in this snapshot (a provider can
	// read several homes). Absent means the read produced no account for
	// this harness: its read failed.
	found, anyListed, idListed, anyUnlisted := false, false, false, false
	for i := range u.Accounts {
		acct := u.Accounts[i]
		if acct.Harness != provider {
			continue
		}
		found = true
		if !acct.Listed {
			continue
		}
		anyListed = true
		if acct.Unlisted {
			anyUnlisted = true
		}
		if a.HasReadyRecord && slices.Contains(acct.ListedIDs, id) {
			idListed = true
		}
	}
	if !found {
		return "The " + provider + " usage read failed in this snapshot."
	}
	// A snapshot written before listings were carried (the Listed field
	// absent on every account) proves no reason; say only what the mail
	// facts say.
	if !anyListed {
		return ""
	}
	if at := u.ReadAt(); !idListed && !at.IsZero() && a.StartedAt.After(at) {
		return "It started after the last usage read."
	}
	if a.HasReadyRecord {
		// Reason (a): a ready record once mapped a native session file to
		// this seat. Any read home listing that id with no usage rows means
		// the session simply has no rows yet; the id absent from every
		// listed home means the file left every folder the board reads —
		// unless any listing for the provider was partial, which hedges.
		if idListed {
			return "Its session has no usage rows yet."
		}
		if anyUnlisted {
			return "The " + provider + " usage read was partial; this session may be among the files it did not read."
		}
		return "The session this seat recorded is not among the sessions the board read. If its harness keeps sessions in another folder, add that folder under usage.homes." + provider + " in the user board file."
	}
	// Reason (b). With no roster name and no ready record, no config key
	// exists to point at.
	if provider == "" {
		return "No session of this seat was found in the folders the board reads."
	}
	return "No session of this seat was found in the folders the board reads. Add the folder under usage.homes." + provider + " in the user board file."
}

// readersCover says whether the usage readers cover the harness.
func readersCover(h string) bool {
	switch h {
	case usage.Claude, usage.Codex, usage.Pi, usage.Agy:
		return true
	}
	return false
}

// lastActivity is the newest attendance fact and its source: the seat's
// newest sent message, its last read of mail, the worker's newest usage
// record, and the started fact (presence) when no wake is live. Presence
// dates when the seat was started, and a live wake refreshes it on its
// own, so it never makes Working (usage alone does) and never counts for
// Off (usage, sent mail and read receipts do): the state table reads
// WorkActivity and EvidenceAt for those. The stall, dormant and limit
// rules read this, unchanged from the first pass. work is the newest
// usage record alone: usage is the one work evidence, and a seat whose
// account the board cannot read (no reader for its harness, or no record
// maps a read home's sessions to it) has work not measured, named by the
// returned reason. Doctor --ops reports presence age and the sent and
// read times; a mailbox only who lists has none of them.
func lastActivity(a RosterAgent, observed time.Time) (at time.Time, source string, work time.Time, workMissing string) {
	newer := func(t time.Time, from string) {
		if t.After(at) {
			at, source = t, from
		}
	}
	for _, u := range a.Usage {
		newer(u.AsOf, "usage")
		if u.AsOf.After(work) {
			work = u.AsOf
		}
	}
	if work.IsZero() {
		workMissing = workNotMeasuredWhy(a)
	}
	newer(a.LastSentAt, "sent")
	newer(a.LastReadAt, "read mail")
	doctorReported := a.Counted || a.CountError != ""
	wakeLive := a.PresenceSource == "notifier_live"
	if doctorReported && !wakeLive && !observed.IsZero() && a.PresenceStatus != "" && a.PresenceStatus != "unknown" {
		at := a.PresenceAt
		if at.IsZero() {
			at = observed.Add(-seconds(a.PresenceAgeSeconds))
		}
		newer(at, "presence")
	}
	return at, source, work, workMissing
}

// workNotMeasuredWhy names why a seat with no usage record has no work
// evidence: a harness the usage readers do not cover, or sessions no AMQ
// record maps to the seat, and the config key that adds a source. A seat
// with any usage record, including a zero-token one, is measured.
func workNotMeasuredWhy(a RosterAgent) string {
	switch a.Harness {
	case usage.Claude, usage.Codex, usage.Pi, usage.Agy:
		return "no usage record maps to this seat; add the harness home under usage.homes in the board configuration"
	}
	return "the usage readers cover claude, codex, pi and agy only; this harness has no work evidence"
}

// workObserved reports whether the seat has evidence that it works, not
// only that it attends its mailbox.
func (st Station) workObserved() bool {
	return !st.WorkActivity.IsZero()
}

// readySince is when the neglect clock for a ready card starts: the later
// of the card's entry into Ready and the tracker item's own last update.
// Card.UpdatedAt is the newest of every item and evidence on the card, so
// a pull request with running checks would reset it for ever; only the
// tracker item itself says the work moved.
func (st Station) readySince(card Card) time.Time {
	latest := card.StageSince
	for _, it := range card.Items {
		if it.Ref.Kind == RefBead && it.UpdatedAt.After(latest) {
			latest = it.UpdatedAt
		}
	}
	return latest
}

// readyNeglected says whether a ready card has sat with this seat past the
// grace while the seat has no fact of any kind (usage, sent mail, read
// receipt) inside the last grace: both windows end at now. WorkMeasured
// gates the call; a seat with no work source is never neglectful.
func (st Station) readyNeglected(card Card, stations []Station, grace time.Duration, now time.Time) bool {
	if !st.WorkMeasured {
		return false
	}
	since := st.readySince(card)
	if since.IsZero() || now.Sub(since) <= grace {
		return false
	}
	return !st.cardOwnerActive(card, stations, grace, now)
}

// cardOwnerActive includes observed activity across the sessions to which the assignment applies.
func (st Station) cardOwnerActive(card Card, stations []Station, window time.Duration, now time.Time) bool {
	if !seatLatestEvidence(st).Before(now.Add(-window)) {
		return true
	}
	// An owner recorded without a session can be working in any session
	// with that handle. A session-qualified assignment stays local.
	if st.HandleSessions > 0 {
		for _, owner := range card.Owners {
			if owner.Kind == OwnerAgent && owner.Handle == st.Handle && owner.Session == "" {
				return handleActiveElsewhere(stations, st, window, now)
			}
		}
	}
	return false
}

// limitWhy names a reached limit and its reset.
func limitWhy(l usage.Limit, now time.Time) string {
	s := limitName(l.Name) + " limit"
	if l.Name == "" {
		s = "limit"
	}
	if l.ResetsAt != nil {
		return s + ", resets " + weekdayTime(*l.ResetsAt, now)
	}
	s += ", reset not reported"
	if !l.AsOf.IsZero() {
		s += ", read " + age(now.Sub(l.AsOf)) + " ago"
	}
	return s
}

// weekdayTime prints a time inside the next day as a clock time, inside the
// next week with its weekday, and later with its date.
func weekdayTime(t, now time.Time) string {
	switch d := t.Sub(now); {
	case d >= 0 && d < 24*time.Hour:
		return t.Local().Format("15:04")
	case d >= 0 && d < 7*24*time.Hour:
		return t.Local().Format("Mon 15:04")
	}
	return t.Local().Format("Jan 2 15:04")
}

// harnessName is the harness as the terminal and JSON faces name it; empty
// for a harness AMQ does not know, so no label stands for an unknown one.
func harnessName(h string) string {
	switch h {
	case usage.Claude:
		return "Claude Code"
	case usage.Codex:
		return "Codex"
	}
	if harness.Lookup(h).Name == harness.Other {
		return ""
	}
	return h
}

// providerNames are the names a page shows for each known harness key: the
// provider's plain name. The terminal faces keep harnessName.
var providerNames = map[string]string{
	harness.Claude: "Claude", harness.Codex: "Codex", harness.Cursor: "Cursor",
	harness.Grok: "Grok", harness.Pi: "Pi", harness.Agy: "Gemini",
}

// floorCounts is the Floor's headline: each state with seats, in table
// order, then the dormant count.
func floorCounts(m Model) (states []string, dormant string) {
	n := map[StationState]int{}
	for _, s := range m.Stations {
		n[s.State]++
	}
	for _, s := range StationStates {
		if n[s] > 0 {
			states = append(states, strconv.Itoa(n[s])+" "+strings.ToLower(s.Title()))
		}
	}
	total := 0
	for _, d := range m.Dormant {
		total += d.Count
	}
	if total > 0 {
		dormant = strconv.Itoa(total) + " dormant mailbox"
		if total != 1 {
			dormant += "es"
		}
		dormant += " in " + pluralize(len(m.Dormant), "session")
	}
	return states, dormant
}

// stationSummary is what a station shows on every face. Every value is
// cleaned for display.
type stationSummary struct {
	Harness, Now, NowStage, NowMore, Shared, Inbox, Activity, Wake, Says, Status, HookLine, DoorbellLine, Older, Limit, Spend string
	// May is the seat's may-wait note from an unconfirmed prompt marker
	// that another state rule outranked: the plate shows it in its notes.
	May string
}

// stationPlateID is the DOM id of a station's plate on the page, from the
// same hash buildFloorPage uses; both faces must never drift.
func stationPlateID(session, handle string) string {
	hash := sha256.Sum256([]byte(session + "/" + handle))
	return "station-" + base64.RawURLEncoding.EncodeToString(hash[:12])
}

func parseHookActivity(activity *presence.HookActivity, now time.Time) (time.Time, bool) {
	if activity == nil {
		return time.Time{}, false
	}
	observed, err := time.Parse(time.RFC3339Nano, activity.ObservedAt)
	if err != nil || activity.State != "running" && activity.State != "idle" || observed.After(now.Add(time.Minute)) {
		return time.Time{}, false
	}
	return observed, true
}

func currentHookActivity(activity *presence.HookActivity, now time.Time, freshFor time.Duration) *presence.HookActivity {
	observed, ok := parseHookActivity(activity, now)
	if !ok || now.Sub(observed) >= freshFor {
		return nil
	}
	return activity
}

func hookActivitySummary(activity *presence.HookActivity, now time.Time, freshFor time.Duration) (current, older string) {
	observed, ok := parseHookActivity(activity, now)
	if !ok {
		return "", ""
	}
	line := activity.State
	if currentHookActivity(activity, now, freshFor) == nil {
		return "", "hook " + line + " last observed " + age(now.Sub(observed)) + " ago"
	}
	line += ", " + age(now.Sub(observed)) + " ago"
	if activity.BackgroundActive {
		line += "; background active"
	}
	return line, ""
}

func (st Station) hasActiveHookTurn(now time.Time, freshFor time.Duration) bool {
	activity := currentHookActivity(st.HookActivity, now, freshFor)
	return activity != nil && (activity.State == "running" || activity.BackgroundActive)
}

func (st Station) hasProvenDoorbellWork() bool {
	return st.DoorbellDelivery != nil &&
		(st.DoorbellDelivery.State == "queued" || st.DoorbellDelivery.State == "turn_running")
}

func projectDoorbellDelivery(d *DoorbellDelivery, now time.Time) *DoorbellDelivery {
	if d == nil {
		return nil
	}
	switch d.State {
	case "queued", "claimed", "turn_running", "held":
	default:
		return nil
	}
	out := &DoorbellDelivery{
		State:      d.State,
		AttemptID:  clean(d.AttemptID),
		Generation: clean(d.Generation),
		Summary:    clean(d.Summary),
		Inspect:    clean(d.Inspect),
	}
	switch d.AgeSource {
	case "enqueued", "oldest_unread", "started", "turn_updated":
		if observed, err := time.Parse(time.RFC3339Nano, d.ObservedAt); err == nil && !observed.After(now.Add(time.Minute)) {
			elapsed := max(int64(now.Sub(observed).Seconds()), 0)
			out.ObservedAt = observed.UTC().Format(time.RFC3339Nano)
			out.AgeSource = d.AgeSource
			out.AgeSeconds = &elapsed
		}
	}
	return out
}

func doorbellDeliverySummary(d *DoorbellDelivery, now time.Time) string {
	projected := projectDoorbellDelivery(d, now)
	if projected == nil {
		return ""
	}
	var label string
	switch projected.State {
	case "queued":
		label = "queued behind current turn"
	case "claimed":
		label = "claimed, start unobserved"
	case "turn_running":
		label = "doorbell turn running"
	case "held":
		label = clean(d.Summary)
	default:
		return ""
	}
	if label == "" {
		return ""
	}
	if projected.ObservedAt != "" && projected.AgeSource != "" {
		if observed, err := time.Parse(time.RFC3339Nano, projected.ObservedAt); err == nil {
			elapsed := max(time.Duration(0), now.Sub(observed))
			switch projected.AgeSource {
			case "enqueued":
				label += " (enqueued " + age(elapsed) + " ago)"
			case "oldest_unread":
				label += " (oldest unread " + age(elapsed) + " ago)"
			case "started":
				label += " (started " + age(elapsed) + " ago)"
			case "turn_updated":
				label += " (last updated " + age(elapsed) + " ago)"
			}
		}
	}
	return label
}

func summarizeStation(st Station, cards map[string]Card, cfg Config, now time.Time) stationSummary {
	s := stationSummary{Harness: clean(harnessName(st.Harness)), Now: "no owned work", Says: cleanTitle(st.Says), Limit: clean(st.LimitNote)}
	// A status is never shown as current: the presence record has no set
	// time for its text, so its only age would be the heartbeat's. Every
	// status reads through the Older notes as "set at an unknown time",
	// once, on every face.
	var olderActivity string
	s.HookLine, olderActivity = hookActivitySummary(st.HookActivity, now, FreshnessWindow(cfg))
	s.DoorbellLine = doorbellDeliverySummary(st.DoorbellDelivery, now)
	// What the plate hides joins the side sheet under Older notes: a note
	// past the freshness window, and every status (the presence record has
	// no set time for its text, so a status is never shown as current).
	var older []string
	if olderActivity != "" {
		older = append(older, olderActivity)
	}
	if st.olderStatus != "" {
		older = append(older, "status “"+cleanTitle(st.olderStatus)+"”")
	}
	if st.olderSays != "" {
		older = append(older, "says “"+cleanTitle(st.olderSays)+"”")
	}
	s.Older = strings.Join(older, " · ")
	if len(st.Now) > 0 {
		c := cards[st.Now[0]]
		s.Now, s.NowStage = cleanTitle(c.Title), c.Stage.Title()
		if s.Now == "" {
			s.Now = clean(c.ID)
		}
		if n := len(st.Now) - 1; n > 0 {
			s.NowMore = "+" + strconv.Itoa(n) + " more"
		}
	}
	if st.HandleSessions > 0 {
		s.Shared = "handle in " + strconv.Itoa(st.HandleSessions) + " sessions"
	}
	switch {
	case !st.Counted:
		s.Inbox = "not counted"
	case st.Eligible == 0 && st.Passive == 0:
		s.Inbox = "empty"
	default:
		s.Inbox = unreadLine(st.Eligible, seconds(st.OldestEligibleUnreadAgeSeconds), st.Passive)
	}
	s.Activity = "activity not observed"
	if !st.LastActivity.IsZero() {
		s.Activity = "active " + age(now.Sub(st.LastActivity)) + " ago (" + st.ActivitySource + ")"
	}
	s.Wake = st.Wake.line("")
	if st.Spend5h != nil {
		s.Spend = clean(spendLine([]Usage{*st.Spend5h}, now))
	}
	s.May = clean(st.DialogMay)
	return s
}
