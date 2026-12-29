package board

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// One function gives the problem rows to amq-board check, the Floor's
// problem list and the health line's count. No face words the problems a
// second time. A stale snapshot, or any model Check refuses, leaves the
// problems NOT KNOWN: the caller says so instead of claiming health.
// publicationFreshness is the read-only guard for a Status selection.
// Preparing a view does not rerun Check; its one projection does that work.
func publicationFreshness(m Model) error {
	if err := CheckFreshnessAt(Snapshot{Generation: m.Generation, PublishedAt: m.PublishedAt}, m.Config, m.GeneratedAt, m.freshness); err != nil {
		return err
	}
	if m.Stale {
		return fmt.Errorf("the board snapshot is stale; run amq-board sync first")
	}
	return nil
}

func healthProblems(m Model, now time.Time) ([]Problem, error) {
	if m.Stale {
		// A stale model never claims health, even when the publication is
		// still inside the freshness window: the snapshot was already
		// marked stale when it was built, so the problems of the live
		// fleet are not known from it.
		if err := CheckFreshnessAt(Snapshot{Generation: m.Generation, PublishedAt: m.PublishedAt}, m.Config, m.GeneratedAt, m.freshness); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("the board snapshot is stale; run amq-board sync first")
	}
	return Check(m, m.Config, now)
}

// HealthLine words the masthead's health field. Empty when the problems
// are not known: a stale snapshot or a refused check claims no health.
func HealthLine(m Model, now time.Time) string {
	problems, err := healthProblems(m, now)
	if err != nil {
		return ""
	}
	problems = ActiveProblems(m, problems, now)
	switch len(problems) {
	case 0:
		return "Fleet: no problems"
	case 1:
		return "Fleet: 1 problem"
	default:
		return "Fleet: " + strconv.Itoa(len(problems)) + " problems"
	}
}

// floorStaleNote is the not-known line of the Floor text and the status JSON.
// Pages say "the notice above", because their out-of-date line has no
// "staleness" word; pageProblemsNote gives them that wording.
const floorStaleNote = "Problems are not known. See the staleness notice above."

func pageProblemsNote(note string) string {
	if note == floorStaleNote {
		return "Problems are not known. See the notice above."
	}
	return note
}

// floorProblems lists the problems for the Floor's rows through the one
// function. When the problems are not known (a stale snapshot, a refused
// check) it returns no rows and writes one muted note into note, so the
// Floor never claims "No problems." from data it cannot read.
func floorProblems(m Model, now time.Time, note *string) []Problem {
	stale := m.Stale || CheckFreshnessAt(Snapshot{Generation: m.Generation, PublishedAt: m.PublishedAt}, m.Config, m.GeneratedAt, m.freshness) != nil
	problems, err := healthProblems(m, now)
	if err != nil {
		if note != nil {
			*note = "Problems are not known: " + shortCheckReason(err) + "."
			if stale {
				*note = floorStaleNote
			}
		}
		return nil
	}
	return ActiveProblems(m, problems, now)
}

// dormantProblemWindow is deliberately longer than the liveness and dialog
// thresholds. It groups proven old obligations; absence of a live wake alone
// never says a seat is dormant.
const dormantProblemWindow = 48 * time.Hour

func dormantActivitySourcesComplete(m Model, st Station) bool {
	amqRead := false
	for _, source := range m.Sources {
		if source.Name != "amq" {
			continue
		}
		amqRead = source.Status == StatusOK && !source.ReadFailed && !source.Partial &&
			!source.ObservedAt.IsZero() && nowWithinFreshness(source.ObservedAt, m.GeneratedAt, m.Config)
	}
	if !amqRead || m.UsageState == UsageOff || m.Usage == nil || !m.Usage.HeldSince.IsZero() ||
		m.usageMeasuredAt.IsZero() || !nowWithinFreshness(m.usageMeasuredAt, m.GeneratedAt, m.Config) {
		return false
	}
	measured := false
	for _, account := range m.Usage.Accounts {
		if account.Harness != st.Harness {
			continue
		}
		for _, worker := range account.Workers {
			if worker.Handle != st.Handle || worker.Session != st.Session {
				continue
			}
			// One complete account cannot prove coverage for the same seat on
			// another matching partial or unlisted account.
			if account.Partial || account.Unlisted || !account.Listed {
				return false
			}
			for _, row := range worker.Usage {
				if row.Partial || row.AsOf.After(m.usageMeasuredAt) {
					return false
				}
			}
			measured = true
		}
	}
	return measured
}

func nowWithinFreshness(measured, now time.Time, cfg Config) bool {
	return !measured.After(now) && now.Sub(measured) <= FreshnessWindow(cfg)
}

func rosterActivity(m Model, a RosterAgent) time.Time {
	observed := time.Time{}
	for _, source := range m.Sources {
		if source.Name == "amq" {
			observed = source.ObservedAt
		}
	}
	at, _, _, _ := lastActivity(a, observed)
	return at
}

func dormantRosterSeat(m Model, p Problem) bool {
	matched := false
	for i := range m.Roster {
		for _, list := range [2][]RosterAgent{m.Roster[i].Agents, m.Roster[i].Quiet} {
			for j := range list {
				a := &list[j]
				if a.Human || a.Handle != p.Handle || (p.Session != "" && a.Session != p.Session) {
					continue
				}
				matched = true
				if a.PresenceSource == "notifier_live" {
					return false
				}
				activity := rosterActivity(m, *a)
				if a.StartedAt.After(activity) {
					activity = a.StartedAt
				}
				if activity.IsZero() || m.GeneratedAt.Sub(activity) <= dormantProblemWindow {
					return false
				}
				// The usage completeness check uses the public station shape only
				// for its session/handle/harness identity; activity comes from the
				// complete roster above, including quiet-folded siblings.
				if !dormantActivitySourcesComplete(m, Station{Session: a.Session, Handle: a.Handle, Harness: a.Harness}) {
					return false
				}
			}
		}
	}
	return matched
}

func dormantDialogStation(m Model, p Problem) (Station, bool) {
	for _, st := range m.Stations {
		// Empty Session is an exact base-mailbox identity for dialogs, not
		// the handle-only wildcard used by shared work obligations.
		if st.Handle == p.Handle && st.Session == p.Session {
			return st, true
		}
	}
	return Station{}, false
}

func dormantProblem(m Model, p Problem, now time.Time) bool {
	switch p.Kind {
	case ProblemSeatSilentOnWork:
		if p.Request == "" || !dormantRosterSeat(m, p) {
			return false
		}
		for _, ask := range m.openWork {
			// Check blanks Session on a deduplicated handle-only problem. Its
			// original ask retains the owning session, so match the handle and
			// request here; an identified non-empty session remains exact.
			if ask.Key == p.Request && ask.Owner.Handle == p.Handle && (p.Session == "" || ask.Owner.Session == p.Session) {
				return !ask.Opened.IsZero() && now.Sub(ask.Opened) > dormantProblemWindow
			}
		}
		return false
	case ProblemSeatWaitsOnDialog:
		st, ok := dormantDialogStation(m, p)
		activity := st.LastActivity
		if st.StartedAt.After(activity) {
			activity = st.StartedAt
		}
		if !ok || st.Wake.Live || activity.IsZero() || now.Sub(activity) <= dormantProblemWindow ||
			!dormantActivitySourcesComplete(m, st) {
			return false
		}
		// A confirmed open dialog remains an active alarm regardless of age.
		// An unconfirmed marker must itself be old; an old seat does not make
		// a recent or undated marker dormant.
		return st.Dialog != nil && st.Dialog.State == "unconfirmed" &&
			!st.Dialog.OpenedAt.IsZero() && now.Sub(st.Dialog.OpenedAt) > dormantProblemWindow
	default:
		return false
	}
}

// activeProblems is the Floor/notification view. Check retains the individual
// obligations as drill-down; this view bounds prolonged-inactive noise and
// points to that complete, owner-remedy-bearing list.
func activeProblemVisible(p Problem, seen map[string]bool) bool {
	if p.Kind != ProblemSeatSilentOnWork {
		return true
	}
	seat := p.Session + "\x00" + p.Handle
	if seen[seat] {
		return false
	}
	seen[seat] = true
	return true
}

// ActiveProblems returns the bounded operator text view of an already
// computed Check list. JSON callers retain the original complete drill-down.
func ActiveProblems(m Model, problems []Problem, now time.Time) []Problem {
	active := make([]Problem, 0, len(problems))
	dormant := map[string]int{}
	seenSilentSeat := map[string]bool{}
	for _, p := range problems {
		if !dormantProblem(m, p, now) {
			if !activeProblemVisible(p, seenSilentSeat) {
				continue
			}
			active = append(active, p)
			continue
		}
		dormant[string(p.Kind)]++
	}
	if n := dormant[string(ProblemSeatSilentOnWork)]; n > 0 {
		words := fmt.Sprintf("%d dormant silent-work alert(s) on seats inactive for more than 48h", n)
		active = append(active, Problem{Kind: ProblemSeatSilentOnWork, words: words, fix: "amq-board check --json",
			Text: words + "; run `amq-board check --json` for every obligation, session, and owner-only withdrawal remedy"})
	}
	return active
}

// shortCheckReason reduces a check refusal to one clause for the Floor line.
func shortCheckReason(err error) string {
	msg := strings.TrimSuffix(err.Error(), ".")
	if msg == "" {
		return "the check refused this snapshot"
	}
	return msg
}

// problemLabel names a kind in two words or fewer.
func problemLabel(k ProblemKind) string {
	switch k {
	case ProblemFleetStalled:
		return "Fleet stalled"
	case ProblemSeatModelError:
		return "Model error"
	case ProblemSeatStalled:
		return "Stalled seat"
	case ProblemSeatWakeDead:
		return "Dead wake"
	case ProblemSeatSilentOnWork:
		return "Silent seat"
	case ProblemSeatWaitsOnDialog:
		return "Waiting prompt"
	case ProblemSeatAtLimit:
		return "Seat at limit"
	case ProblemSeatOverWIP:
		return "Seat over WIP"
	case ProblemBoardOverWIP:
		return "Board over WIP"
	case ProblemAccountNearCap:
		return "Account near cap"
	case ProblemReadyNotBegun:
		return "Ready unstarted"
	case ProblemNotWorked:
		return "Work stalled"
	case ProblemReplyOverdue:
		return "Reply overdue"
	case ProblemInstructionOverdue:
		return "Instruction overdue"
	case ProblemPromiseOverdue:
		return "Promise overdue"
	case ProblemNewsOverdue:
		return "News overdue"
	case ProblemBoardStale:
		return "Stale board"
	case ProblemSourceFailed:
		return "Source failed"
	case ProblemDecisionWithoutOptions:
		return "Missing options"
	case ProblemDoorWithoutGo:
		return "Door without go"
	case ProblemCardUnblocked:
		return "Card unblocked"
	case ProblemStackBaseMerged:
		return "Base merged"
	case ProblemMergedPROpenBead:
		return "Merged PR with open bead"
	case ProblemMergedPRReviewOpen:
		return "Merged review open"
	case ProblemPRReadyToMerge:
		return "PR ready to merge"
	case ProblemPRGreenNeedsApproval:
		return "PR green, needs approval"
	case ProblemPRCIFailed:
		return "PR CI failed"
	case ProblemPRUnreviewed:
		return "PR unreviewed"
	case ProblemPRReviewRounds:
		return "Review needs ruling"
	}
	return string(k)
}

// seatPlateID returns the DOM id of a problem seat's plate, "" when the
// seat has no plate or no single plate (a handle shared across sessions
// has one mailbox each, and Check blanks its Session for those).
func seatPlateID(m Model, p Problem) string {
	if p.Handle == "" {
		return ""
	}
	for _, st := range m.Stations {
		if st.Handle == p.Handle && st.HandleSessions == 0 && st.Session == p.Session {
			return stationPlateID(st.Session, st.Handle)
		}
	}
	for _, st := range m.Stations {
		if st.Handle == p.Handle && st.HandleSessions > 0 && p.Session == "" {
			return stationPlateID(st.Session, st.Handle)
		}
	}
	return ""
}
