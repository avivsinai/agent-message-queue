package board

import (
	"encoding/json"
	"strings"
	"time"
)

// retainDialogIncidents carries a formerly notified prompt marker only while
// the exact seat has no usage, sent-mail, or drain fact newer than its loss.
// Marker disappearance is not activity. Retained markers are unconfirmed:
// they preserve recovery evidence, never proof that the prompt is still open.
func retainDialogIncidents(previous []RosterEntry, usage *UsageView, next []RosterEntry, delivered map[deliveredEntry]time.Time, lostAt time.Time) {
	current := make(map[string]int, len(next))
	for i := range next {
		current[next[i].Session+"\x00"+next[i].Handle] = i
	}
	for i := range previous {
		old := &previous[i]
		j, ok := current[old.Session+"\x00"+old.Handle]
		if !ok || !dialogHoldsSeat(old.Dialog) || dialogHoldsSeat(next[j].Dialog) {
			continue
		}
		opened, err := time.Parse(time.RFC3339, old.Dialog.OpenedAt)
		if err != nil || opened.IsZero() {
			continue
		}
		lost := old.DialogLostAt
		if lost.IsZero() {
			lost = lostAt
		}
		if seatActivityAfter(usage, next[j], lost) {
			continue
		}
		problem := Problem{Kind: ProblemSeatWaitsOnDialog, Session: old.Session, Handle: old.Handle, CardID: opened.UTC().Format(time.RFC3339)}
		if !incidentDelivered(delivered, problem.Incident()) {
			continue
		}
		marker := *old.Dialog
		marker.State = "unconfirmed"
		marker.OpenedAt = opened.UTC().Format(time.RFC3339)
		marker.AgeSeconds = 0
		next[j].Dialog = &marker
		next[j].RetainedDialog = true
		next[j].DialogLostAt = lost
	}
}

func seatActivityAfter(usage *UsageView, seat RosterEntry, opened time.Time) bool {
	if seat.LastSentAt.After(opened) || seat.LastReadAt.After(opened) {
		return true
	}
	if usage == nil {
		return false
	}
	for _, account := range usage.Accounts {
		for _, worker := range account.Workers {
			if worker.Session != seat.Session || worker.Handle != seat.Handle {
				continue
			}
			for _, row := range worker.Usage {
				if row.AsOf.After(opened) {
					return true
				}
			}
		}
	}
	return false
}

func incidentDelivered(delivered map[deliveredEntry]time.Time, incident string) bool {
	for pair := range delivered {
		if pair.Incident == incident {
			return true
		}
	}
	return false
}

// retainedDialogNotice reconstructs a notified marker when an older snapshot
// already dropped it. A newer snapshot records the marker at acquisition;
// this read-only join keeps the existing daemon's next check recoverable.
func retainedDialogNotice(entry deliveredEntry, deliveredAt time.Time, session string, model Model) (Problem, time.Time, bool) {
	if entry.To != reservedHuman || entry.Session != session {
		return Problem{}, time.Time{}, false
	}
	var parts []string
	if err := json.Unmarshal([]byte(entry.Incident), &parts); err != nil || len(parts) != 4 || ProblemKind(parts[0]) != ProblemSeatWaitsOnDialog || parts[3] == "unknown" {
		return Problem{}, time.Time{}, false
	}
	opened, err := time.Parse(time.RFC3339, parts[3])
	if err != nil {
		return Problem{}, time.Time{}, false
	}
	// Legacy history proves only that the marker was still present at the
	// first delivery. Reminder history cannot move that recovery bound.
	activityBound := opened
	base, _ := json.Marshal(parts)
	if entry.Incident == string(base) && deliveredAt.After(activityBound) {
		activityBound = deliveredAt
	}
	for _, st := range model.Stations {
		if st.Session == parts[1] && st.Handle == parts[2] && (st.Dialog == nil || st.Dialog.State != "open" && st.Dialog.State != "unconfirmed") && !stationActivityAfter(st, activityBound) {
			st.Dialog = &SeatDialog{State: "unconfirmed", OpenedAt: opened}
			problem, ok := st.waitingDialogProblem(model.GeneratedAt)
			return problem, opened, ok
		}
	}
	return Problem{}, opened, false
}

func stationActivityAfter(st Station, opened time.Time) bool {
	return st.WorkActivity.After(opened) || st.lastReadAt.After(opened) || st.lastSentAt.After(opened) ||
		(st.ActivitySource == "sent" || st.ActivitySource == "read mail") && st.LastActivity.After(opened)
}

func dialogOwnerNoticeCount(delivered map[deliveredEntry]time.Time, incident, recipient string) int {
	count := 0
	for pair, sentAt := range delivered {
		base := dialogBaseIncident(pair.Incident)
		if pair.To == recipient && !sentAt.IsZero() && base == incident && (pair.Incident == incident || strings.HasPrefix(pair.Incident, incident+"#reminder-")) {
			count++
		}
	}
	return count
}

func stForProblem(model Model, problem Problem) (Station, bool) {
	for _, st := range model.Stations {
		if st.Session == problem.Session && st.Handle == problem.Handle {
			return st, true
		}
	}
	return Station{}, false
}

func dialogBaseIncident(incident string) string {
	base, _, _ := strings.Cut(incident, "#reminder-")
	return base
}

func dialogInspectionNotice(text string, st Station) string {
	if !validHandle(st.Handle) {
		return text
	}
	command := "amq wake check --me " + st.Handle + " --json --locate-seat"
	if st.Session != "" && validHandle(st.Session) {
		command += " --session " + st.Session
	}
	return text + "; inspect the seat's terminal pane: `" + command + "`"
}

// lostDialogCandidate keeps ordinary commits off the ledger and usage joins.
// Retention matters only when a previously held marker is absent in the next
// roster for the same exact seat.
func lostDialogCandidate(previous, next []RosterEntry) bool {
	current := make(map[string]bool, len(next))
	for _, seat := range next {
		if dialogHoldsSeat(seat.Dialog) {
			current[seat.Session+"\x00"+seat.Handle] = true
		}
	}
	for _, old := range previous {
		if dialogHoldsSeat(old.Dialog) && !current[old.Session+"\x00"+old.Handle] {
			return true
		}
	}
	return false
}
