package board

import (
	"strconv"
	"time"
)

// One function gives the problem rows to amq-board check, the Floor's
// problem list and the health line's count. No face words the problems a
// second time. A stale snapshot claims no health; the stale alert says why.
func healthProblems(m Model, now time.Time) ([]Problem, error) {
	if m.Stale {
		return nil, nil
	}
	return Check(m, m.Config, now)
}

// HealthLine words the masthead's health field.
func HealthLine(m Model, now time.Time) string {
	if m.Stale {
		return ""
	}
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

// problemLabel names a kind in two words or fewer.
func problemLabel(k ProblemKind) string {
	switch k {
	case ProblemSeatStalled:
		return "Stalled seat"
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
	}
	return string(k)
}

// floorProblems lists the problems for the Floor's rows and the health
// line, through the one function.
func floorProblems(m Model, now time.Time) []Problem {
	problems, _ := healthProblems(m, now)
	return problems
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
