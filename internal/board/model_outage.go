package board

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	// modelOutageCause is the whole identity of an outage inside its session,
	// so a seat that joins or leaves the list does not start a new incident.
	modelOutageCause        = "model:connection"
	modelOutageMinimumSeats = 2
	// modelOutageSettle is longer than the widest gap between two automatic
	// retries, so an older failure is one that the retries did not repeat.
	modelOutageSettle = modelRetryInterval * 3 / 2
)

// inModelOutage reports a seat whose last turn ended on a connection failure
// that no answer has resolved. A seat that keeps an old failure after a peer
// completed a turn did not resume with the service, so its own state counts.
func inModelOutage(m Model, st Station, now time.Time) bool {
	stop := st.ModelStop
	if !st.Counted || !stop.Retry || stop.Detail == "" || stop.At.IsZero() {
		return false
	}
	return now.Sub(stop.At) <= modelOutageSettle || !completedTurnAfter(m, st.Session, stop.At)
}

func completedTurnAfter(m Model, session string, at time.Time) bool {
	return slices.ContainsFunc(m.Stations, func(st Station) bool {
		return st.Session == session && st.ModelStop.Completed && st.ModelStop.At.After(at)
	})
}

// groupModelOutages gives each session with two or more seats in one outage a
// single problem. The model errors and the stalls of these seats are its
// effects, so they are part of its text and not problems of their own.
func groupModelOutages(m Model, now time.Time, problems []Problem) []Problem {
	outages := map[string][]Station{}
	for _, st := range m.Stations {
		if inModelOutage(m, st, now) {
			outages[st.Session] = append(outages[st.Session], st)
		}
	}
	for _, session := range sortedKeys(outages) {
		seats := outages[session]
		if len(seats) < modelOutageMinimumSeats {
			continue
		}
		slices.SortFunc(seats, func(a, b Station) int { return strings.Compare(a.Handle, b.Handle) })
		var causes []string
		for _, st := range seats {
			// Two examples name the cause; details can differ by request id.
			if len(causes) < 2 && !slices.Contains(causes, st.ModelStop.Detail) {
				causes = append(causes, st.ModelStop.Detail)
			}
		}
		head := fmt.Sprintf("%d seats share one model error: no connection to the model service (%s). Automatic connection retries are on.", len(seats), strings.Join(causes, " | "))
		text, notice := head, head
		outage := Problem{Kind: ProblemFleetStalled, Session: session, CardID: modelOutageCause}
		for _, st := range seats {
			line := fmt.Sprintf("\n- %s: last model error at %s", participantLabel(Participant{Session: session, Handle: st.Handle}), st.ModelStop.At.UTC().Format(time.RFC3339))
			text, notice = text+line, notice+line
			problems = slices.DeleteFunc(problems, func(p Problem) bool {
				if p.Session != session || p.Handle != st.Handle || p.Kind != ProblemSeatModelError && !isSharedStallProblem(p) {
					return false
				}
				text += "; " + p.Text
				if p.Kind == ProblemSeatModelError {
					outage.groupedRetryEvidence = append(outage.groupedRetryEvidence, p)
				}
				return true
			})
		}
		outage.Text, outage.noticeText = text, notice
		problems = append(problems, outage)
	}
	return problems
}

// modelOutageNoticeRetained keeps the one notice of an outage while a seat is
// still in it. With no such seat, only a turn completed after the notice shows
// that the service returned: an incomplete read also shows no failed seat.
func modelOutageNoticeRetained(incident string, deliveredAt time.Time, m Model, now time.Time) bool {
	var key []string
	if json.Unmarshal([]byte(incident), &key) != nil || len(key) != 4 || key[0] != string(ProblemFleetStalled) || key[3] != modelOutageCause {
		return false
	}
	return !completedTurnAfter(m, key[1], deliveredAt) || slices.ContainsFunc(m.Stations, func(st Station) bool {
		return st.Session == key[1] && inModelOutage(m, st, now)
	})
}
