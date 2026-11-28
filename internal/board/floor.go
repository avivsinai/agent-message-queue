package board

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// StationState is a seat's state on the Floor. The board cannot see a
// process, so no state says a worker runs or has stopped: each one names the
// evidence it rests on, and missing evidence is Unknown.
type StationState string

const (
	StationLimit       StationState = "limit_reached"
	StationStalled     StationState = "stalled"
	StationWorking     StationState = "working"
	StationQuiet       StationState = "quiet"
	StationNotMeasured StationState = "not_measured"
	StationOff         StationState = "off"
	StationUnknown     StationState = "unknown"
	// stationDormant folds a mailbox into the dormant count; it is never a
	// station's state.
	stationDormant StationState = "dormant"
)

// StationStates is the Floor's order: the rule order of the state table.
var StationStates = []StationState{StationLimit, StationStalled, StationWorking, StationOff, StationNotMeasured, StationQuiet, StationUnknown}

// Title is the state word.
func (s StationState) Title() string {
	switch s {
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
	case StationLimit:
		return "■"
	case StationStalled:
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
	State    StationState `json:"state"`
	StateWhy string       `json:"state_why"`
	// Now names the current cards the handle owns, most advanced stage
	// first.
	Now []string `json:"now"`
	// HandleSessions is set when a card names the handle without a session
	// and the handle has a mailbox in that many sessions: the card is listed
	// under each of them, and the board does not guess which one works on it.
	HandleSessions int `json:"handle_sessions,omitempty"`
	// Says is the agent's presence note: a self-report, quoted, never a
	// fact. It is shown with its age and hidden once older than the
	// freshness window; the side sheet keeps it under Older notes.
	Says string `json:"says,omitempty"`
	// OlderSays is a note older than the freshness window, with its age in
	// OlderSaysAge; the plate hides it, the side sheet keeps it.
	OlderSays    string `json:"older_says,omitempty"`
	OlderSaysAge string `json:"older_says_age,omitempty"`
	// OlderStatus is a presence status past the freshness window, or one
	// whose record carries no time for its text. The presence record has
	// no set time for the status text at all, so a live status never
	// reaches the plate: the side sheet keeps every status under Older
	// notes, set at an unknown time.
	OlderStatus string `json:"older_status,omitempty"`
	Counted     bool   `json:"counted"`
	CountError  string `json:"count_error,omitempty"`
	Unread      int    `json:"unread"`
	// OldestUnreadAgeSeconds is the oldest unread message's age at the
	// projection time, dated from when AMQ was read.
	OldestUnreadAgeSeconds float64 `json:"oldest_unread_age_seconds,omitempty"`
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
	// not work. The Off rule and the ready-work alarm read it.
	EvidenceAt time.Time   `json:"evidence_at,omitzero"`
	Wake       StationWake `json:"wake"`
	// Limit is the account's reached limit while its reset is ahead. When
	// the seat, or any session of the account, was active after the limit
	// was read, LimitNote says so and the state comes from the other rules.
	Limit     *usage.Limit `json:"limit,omitempty"`
	LimitNote string       `json:"limit_note,omitempty"`
	Spend5h   *Usage       `json:"spend_5h,omitempty"`
}

// StationWake is the seat's wake as presence and doctor report it.
type StationWake struct {
	Live   bool   `json:"live"`
	Mode   string `json:"mode,omitempty"`
	Reason string `json:"reason,omitempty"`
	Parked bool   `json:"doorbell_parked,omitempty"`
}

// DormantMailboxes counts one session's mailboxes with no recent evidence.
type DormantMailboxes struct {
	Session string `json:"session"`
	Count   int    `json:"count"`
}

// nowStages are the stages a seat's current work is listed from, most
// advanced first.
var nowStages = map[Stage]int{StageInProgress: 0, StageInReview: 1, StageReady: 2, StageBlocked: 3}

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
	for _, col := range m.Columns {
		for _, c := range col.Cards {
			rank, ok := nowStages[c.Stage]
			if !ok {
				continue
			}
			for _, o := range c.Owners {
				if o.Kind != OwnerAgent || o.Handle == "" {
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
	handleSessions := map[string]int{}
	for _, rs := range m.Roster {
		for _, a := range append(append([]RosterAgent{}, rs.Agents...), rs.Quiet...) {
			handleSessions[a.Handle]++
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
			ownsWork := len(work) > 0
			if shared := byHandle[a.Handle]; len(shared) > 0 {
				work = append(work, shared...)
				// A card that names only the handle is this seat's work
				// when no other session has the handle.
				ownsWork = ownsWork || handleSessions[a.Handle] == 1
			}
			// The notifier handle stays on the Floor when it is a seat by
			// evidence: it owns a card, has usage, a live wake, or unread
			// mail. Only an observer that is no seat anywhere folds out.
			if notifier != "" && a.Handle == notifier && !ownsWork && len(a.Usage) == 0 && a.PresenceSource != "notifier_live" && a.UnreadCount == 0 {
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
			st := newStation(a, ownsWork, observed, cfg, now)
			if st.State == stationDormant {
				dormant++
				continue
			}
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

// newStation applies the seat table to one mailbox, first match wins. A
// mailbox with no live wake, no owned work, no activity inside the liveness
// window, and no unread mail newer than stale_after is dormant; so is one
// whose mail is fresh but whose last activity is older than stale_after,
// so an abandoned mailbox that receives mail does not alarm. Then, first
// match wins: 1 Limit reached (unchanged), 2 Stalled (unchanged), 3 Working
// (measured and the newest usage record inside the liveness window;
// presence, sent mail and read receipts never make it), 4 Off (no live
// wake and no fact of any kind - usage, sent mail, read receipt - inside
// the window, for measured and unmeasured seats alike), 5 Not measured
// (no work-evidence source, with the reason why), 6 Quiet (measured, not
// Working), 7 Unknown (as before). ownsWork is whether a current card
// names this seat; observed is when AMQ was read, which dates the unread
// ages.
func newStation(a RosterAgent, ownsWork bool, observed time.Time, cfg Config, now time.Time) Station {
	st := Station{
		Session: a.Session, Handle: a.Handle, Harness: a.Harness, Now: []string{},
		Says: modelPresenceNote(a, now, cfg), Counted: a.Counted, CountError: a.CountError,
		Unread: a.UnreadCount,
		Wake:   StationWake{Live: a.PresenceSource == "notifier_live", Mode: a.NotifierMode, Reason: a.NotifierReason, Parked: a.DoorbellParked},
	}
	st.OlderSays = olderNote(a.Note, a.NoteAt, now, FreshnessWindow(cfg))
	if st.OlderSays != "" {
		st.Says = ""
	}
	// The presence record carries no time for the status text (its
	// last-seen time is refreshed by every wake Touch), so a status is
	// never shown as current: the side sheet keeps it under Older notes.
	switch a.PresenceStatus {
	case "", "active", "idle", "unknown":
	default:
		st.OlderStatus = a.PresenceStatus + " (set at an unknown time)"
	}
	workAt, workSrc, workOnly, workWhy := lastActivity(a, observed)
	st.LastActivity, st.ActivitySource, st.WorkActivity = workAt, workSrc, workOnly
	st.WorkMeasured, st.WorkWhyMissing = workWhy == "", workWhy
	st.EvidenceAt = newestEvidence(a)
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
	// Rule 3 reads the newest usage record alone.
	workRecent := st.WorkMeasured && !st.WorkActivity.IsZero() && now.Sub(st.WorkActivity) < cfg.LivenessWindow
	// Rule 4 reads every fact with a time: usage, sent mail, read receipt.
	// Presence is never on it: presence dates when the seat was started,
	// and a live wake refreshes it on its own.
	evidence := st.EvidenceAt
	evidenceRecent := !evidence.IsZero() && now.Sub(evidence) < cfg.LivenessWindow
	// The oldest unread age was measured when AMQ was read; the mail
	// arrived then, and its age grows with the render time.
	read := observed
	if read.IsZero() {
		read = now
	}
	arrived := read.Add(-seconds(a.OldestUnreadAgeSeconds))
	oldest := now.Sub(arrived)
	if a.UnreadCount > 0 {
		st.OldestUnreadAgeSeconds = oldest.Seconds()
	}
	freshMail := a.Counted && a.UnreadCount > 0 && oldest < cfg.StaleAfter && !staleActivity
	if !a.ValidHandle || !st.Wake.Live && !ownsWork && !recent && !freshMail {
		st.State = stationDormant
		return st
	}

	if l := a.LimitReached; l != nil && (l.ResetsAt == nil || l.ResetsAt.After(now)) {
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
	unread := pluralize(a.UnreadCount, "unread message") + ", oldest " + age(oldest)
	switch {
	case a.Counted && a.UnreadCount > 0 && oldest > cfg.LivenessWindow && known && last.Before(arrived):
		// Unread mail past the bound is evidence by itself, whatever the
		// seat's work coverage: the stall rule never needs usage.
		st.State, st.StateWhy = StationStalled, unread+"; last activity "+age(now.Sub(last))+" ago"
	case workRecent:
		// The newest usage record inside the liveness window is the one
		// evidence the seat works. Presence, sent mail and read mail never
		// make Working: a live wake refreshes presence, and mail only shows
		// the seat attends its mailbox.
		st.State, st.StateWhy = StationWorking, "Usage "+age(now.Sub(st.WorkActivity))+" ago."
	case !st.Wake.Live && !evidenceRecent:
		// No live wake and no fact of any kind inside the window, measured
		// or not: the seat is off.
		st.State, st.StateWhy = StationOff, offWhy(now, st.EvidenceAt, st.WorkMeasured, st.WorkWhyMissing)
	case !a.Counted:
		st.State, st.StateWhy = StationUnknown, "inbox not counted"
		if a.CountError != "" {
			st.StateWhy += ": " + a.CountError
		}
	case a.UnreadCount > 0 && !known:
		st.State, st.StateWhy = StationUnknown, unread+"; activity not observed"
	case !st.WorkMeasured:
		// The seat has a fact - a live wake, fresh mail - but no work
		// source at all.
		st.State, st.StateWhy = StationNotMeasured, whyNotMeasured(a, now, observed)
	default:
		// Measured, not Working: its newest usage says when it last worked.
		st.State, st.StateWhy = StationQuiet, quietWhy(st, now)
	}
	return st
}

// newestEvidence is the newest fact of any kind: usage, sent mail, or a
// read receipt. Presence is never on it.
func newestEvidence(a RosterAgent) time.Time {
	at := a.LastSentAt
	if a.LastReadAt.After(at) {
		at = a.LastReadAt
	}
	for _, u := range a.Usage {
		if u.AsOf.After(at) {
			at = u.AsOf
		}
	}
	return at
}

// quietWhy is Quiet's reason: when the seat last worked, plus the newest
// mail fact when it is newer than that.
func quietWhy(st Station, now time.Time) string {
	s := "Usage " + age(now.Sub(st.WorkActivity)) + " ago."
	if (st.ActivitySource == "sent" || st.ActivitySource == "read mail") && st.LastActivity.After(st.WorkActivity) {
		s += " " + mailFactName(st.ActivitySource) + " " + age(now.Sub(st.LastActivity)) + " ago."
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
// liveness window, measured or not. It names the newest mail fact, or
// notes the seat has none, and carries the work-coverage detail for an
// unmeasured seat.
func offWhy(now time.Time, evidence time.Time, measured bool, whyMissing string) string {
	s := "No wake, and no fact inside the liveness window."
	if !evidence.IsZero() {
		s = "No wake, and nothing newer than " + age(now.Sub(evidence)) + "."
	}
	if !measured {
		s += " " + whyMissing
	}
	return s
}

// whyNotMeasured explains why the board has no work evidence for a seat
// that is otherwise present. Sentence one names why: (a) a ready AMQ
// record ties a native session id to this seat and no usage row came back
// from it, (b) the harness has a reader and no record maps a read home's
// sessions to it, or (c) the harness has no reader at all. Sentence two
// says what is known: the newest mail fact, or, when there is neither,
// how long ago the seat was started. Only (a) and (b) carry the config
// detail; (c) has nothing to add.
func whyNotMeasured(a RosterAgent, now, observed time.Time) string {
	var why string
	switch a.Harness {
	case usage.Claude, usage.Codex, usage.Pi:
		if a.HasReadyRecord {
			// Reason (a): the reader covers the harness, a ready record
			// once mapped a session file to this seat, and no usage row
			// came back from it: the file left every folder the board
			// reads.
			why = "Its session file is not in a folder the board reads."
		} else {
			// Reason (b).
			why = "No session of this seat was found in the folders the board reads."
		}
		why += " Add the folder under usage.homes." + a.Harness + " in the user board file."
	default:
		// Reason (c): nothing to add.
		why = "The board has no usage reader for this harness."
	}
	known := "Started " + age(seconds(a.PresenceAgeSeconds)) + " ago, no work seen yet."
	if at := newestEvidence(a); !at.IsZero() {
		name := "Sent mail"
		if a.LastReadAt.After(a.LastSentAt) {
			name = "Read mail"
		}
		known = name + " " + age(now.Sub(at)) + " ago."
	}
	return why + " " + known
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
		newer(observed.Add(-seconds(a.PresenceAgeSeconds)), "presence")
	}
	return at, source, work, workMissing
}

// workNotMeasuredWhy names why a seat with no usage record has no work
// evidence: a harness the usage readers do not cover, or sessions no AMQ
// record maps to the seat, and the config key that adds a source. A seat
// with any usage record, including a zero-token one, is measured.
func workNotMeasuredWhy(a RosterAgent) string {
	switch a.Harness {
	case usage.Claude, usage.Codex, usage.Pi:
		return "no usage record maps to this seat; add the harness home under usage.homes in the board configuration"
	}
	return "the usage readers cover claude, codex and pi only; this harness has no work evidence"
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
func (st Station) readyNeglected(card Card, grace time.Duration, now time.Time) bool {
	if !st.WorkMeasured {
		return false
	}
	since := st.readySince(card)
	if since.IsZero() || now.Sub(since) <= grace {
		return false
	}
	return st.EvidenceAt.IsZero() || st.EvidenceAt.Before(now.Add(-grace))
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

// harnessName is the harness as the owner knows it; empty for a harness
// AMQ does not know, so no label stands for an unknown one.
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
	Harness, Now, NowStage, NowMore, Shared, Inbox, Activity, Wake, Says, Older, Limit, Spend string
}

func summarizeStation(st Station, cards map[string]Card, cfg Config, now time.Time) stationSummary {
	s := stationSummary{Harness: clean(harnessName(st.Harness)), Now: "no owned work", Says: cleanTitle(st.Says), Limit: clean(st.LimitNote)}
	// The presence record has no time for the status text, so a status is
	// never current: the side sheet keeps it under Older notes, set at an
	// unknown time. A note past the freshness window joins it there.
	var older []string
	if st.OlderStatus != "" {
		older = append(older, "status “"+cleanTitle(st.OlderStatus)+"”")
	}
	if st.OlderSays != "" {
		older = append(older, "says “"+cleanTitle(st.OlderSays)+"”")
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
	case st.Unread == 0:
		s.Inbox = "empty"
	default:
		s.Inbox = strconv.Itoa(st.Unread) + " unread · oldest " + age(seconds(st.OldestUnreadAgeSeconds))
	}
	s.Activity = "activity not observed"
	if !st.LastActivity.IsZero() {
		s.Activity = "active " + age(now.Sub(st.LastActivity)) + " ago (" + st.ActivitySource + ")"
	}
	s.Wake = "no wake"
	if st.Wake.Live {
		s.Wake = "wake live"
		if st.Wake.Mode != "" {
			s.Wake += " (" + clean(st.Wake.Mode) + ")"
		}
	}
	if st.Wake.Parked {
		s.Wake += " · doorbell parked"
	}
	if st.Spend5h != nil {
		s.Spend = clean(spendLine([]Usage{*st.Spend5h}, now, false))
	}
	return s
}
