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
	switch len(problems) {
	case 0:
		return "Fleet: no problems"
	case 1:
		return "Fleet: 1 problem"
	default:
		return "Fleet: " + strconv.Itoa(len(problems)) + " problems"
	}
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
				*note = "Problems are not known. See the staleness notice above."
			}
		}
		return nil
	}
	return problems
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
	case ProblemSeatModelError:
		return "Model error"
	case ProblemSeatStalled:
		return "Stalled seat"
	case ProblemSeatSilentOnWork:
		return "Silent seat"
	case ProblemSeatWaitsOnDialog:
		return "Waiting prompt"
	case ProblemSeatAtLimit:
		return "Seat at limit"
	case ProblemAccountNearCap:
		return "Account near cap"
	case ProblemReadyNotBegun:
		return "Ready unstarted"
	case ProblemNotWorked:
		return "Work stalled"
	case ProblemReplyOverdue:
		return "Reply overdue"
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
	case ProblemPRReadyToMerge:
		return "PR ready to merge"
	case ProblemPRGreenNeedsApproval:
		return "PR green, needs approval"
	case ProblemPRCIFailed:
		return "PR CI failed"
	case ProblemPRUnreviewed:
		return "PR unreviewed"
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
