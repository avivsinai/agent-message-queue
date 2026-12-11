package board

import (
	"encoding/json"
	"strings"
	"time"
)

// retainDialogIncidents carries a formerly notified prompt marker only while
// the exact seat has no usage, sent-mail, or drain fact newer than its open.
// Marker disappearance is not activity. Retained markers are unconfirmed:
// they preserve recovery evidence, never proof that the prompt is still open.
func retainDialogIncidents(previous []RosterEntry, stations []Station, next []RosterEntry, delivered map[deliveredEntry]time.Time) {
	current := make(map[string]int, len(next))
	for i := range next {
		current[next[i].Session+"\x00"+next[i].Handle] = i
	}
	for i := range previous {
		old := &previous[i]
		if old.RetainedDialog && old.Dialog != nil {
			old.Dialog.State = "unconfirmed"
			old.Dialog.AgeSeconds = 0
		}
		j, ok := current[old.Session+"\x00"+old.Handle]
		if !ok || !dialogHoldsSeat(old.Dialog) || dialogHoldsSeat(next[j].Dialog) {
			continue
		}
		opened, err := time.Parse(time.RFC3339, old.Dialog.OpenedAt)
		if err != nil || opened.IsZero() || seatActivityAfter(stations, next[j], opened) {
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
	}
}

func seatActivityAfter(stations []Station, seat RosterEntry, opened time.Time) bool {
	if seat.LastSentAt.After(opened) || seat.LastReadAt.After(opened) {
		return true
	}
	for _, st := range stations {
		if st.Session == seat.Session && st.Handle == seat.Handle {
			return st.WorkActivity.After(opened)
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
func retainedDialogNotice(entry deliveredEntry, model Model) (Problem, time.Time, bool) {
	if entry.To != reservedHuman {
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
	for _, st := range model.Stations {
		if st.Session == parts[1] && st.Handle == parts[2] && st.Dialog == nil && !stationActivityAfter(st, opened) {
			st.Dialog = &SeatDialog{State: "unconfirmed", OpenedAt: opened}
			problem, ok := st.waitingDialogProblem(model.GeneratedAt)
			return problem, opened, ok
		}
	}
	return Problem{}, opened, false
}

func stationActivityAfter(st Station, opened time.Time) bool {
	return st.WorkActivity.After(opened) || st.lastReadAt.After(opened) ||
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
	return text + "; inspect the seat's terminal pane: `amq wake check --me " + st.Handle + " --json --locate-seat`"
}
