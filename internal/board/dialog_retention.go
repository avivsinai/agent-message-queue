package board

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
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

// RemoteOpenDialog is one bounded, read-only open dialog row reported by
// amq-remote for notice-time owner guidance. It carries no prompt text.
type RemoteOpenDialog struct {
	ID          string
	Root        string
	Handle      string
	Tool        string
	ChannelName string
	AnswerHint  string
}

var remoteDialogIDRe = regexp.MustCompile(`^d-[0-9a-f]{32}$`)

func dialogLocateCommand(st Station) string {
	if !validHandle(st.Handle) {
		return ""
	}
	command := "amq wake check --me " + st.Handle + " --json --locate-seat"
	if st.Session != "" && validHandle(st.Session) {
		command += " --session " + st.Session
	}
	return command
}

func dialogInspectionNotice(text string, st Station) string {
	command := dialogLocateCommand(st)
	if command == "" {
		return text
	}
	return text + "; inspect the seat's terminal pane: `" + command + "`"
}

func dialogOwnerRemoteNotice(text string, st Station, remote RemoteOpenDialog) string {
	channel := sanitizeRemoteDialogField(remote.ChannelName)
	hint := sanitizeRemoteDialogField(remote.AnswerHint)
	if channel == "" || hint == "" || !remoteDialogIDRe.MatchString(remote.ID) {
		return dialogInspectionNotice(text, st)
	}
	remoteLine := fmt.Sprintf("answer in Buzz channel %q (dialog %s): %s", channel, remote.ID, hint)
	command := dialogLocateCommand(st)
	if command == "" {
		return text + "; " + remoteLine
	}
	return text + "; " + remoteLine + "; or inspect the seat's terminal pane: `" + command + "`"
}

func sanitizeRemoteDialogField(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	lastSpace := false
	for _, r := range strings.TrimSpace(value) {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsControl(r) {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if r == ' ' {
			if lastSpace {
				continue
			}
			lastSpace = true
		} else {
			lastSpace = false
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func canonicalBoardPath(path string) string {
	if path == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// matchRemoteOpenDialog joins one floor dialog problem to an open, posted,
// answerable remote dialog by exact seat identity (baseRoot, session, handle)
// and dialog_id when known. Multiple candidate dialogs without a dialog_id
// match fail closed rather than guessing by timestamp.
func matchRemoteOpenDialog(dialogs []RemoteOpenDialog, baseRoot string, problem Problem) (RemoteOpenDialog, bool) {
	if len(dialogs) == 0 || baseRoot == "" || problem.ambiguousSession || !validHandle(problem.Handle) {
		return RemoteOpenDialog{}, false
	}
	seatRoot := baseRoot
	if problem.Session != "" {
		if !validHandle(problem.Session) {
			return RemoteOpenDialog{}, false
		}
		seatRoot = filepath.Join(baseRoot, problem.Session)
	}
	wantRoot := canonicalBoardPath(seatRoot)
	var seatMatches []RemoteOpenDialog
	for _, d := range dialogs {
		if !remoteDialogIDRe.MatchString(d.ID) || d.Handle != problem.Handle || canonicalBoardPath(d.Root) != wantRoot {
			continue
		}
		if sanitizeRemoteDialogField(d.ChannelName) == "" || sanitizeRemoteDialogField(d.AnswerHint) == "" {
			continue
		}
		if problem.dialogID != "" {
			if d.ID != problem.dialogID {
				continue
			}
			if problem.dialogWhat != "" && d.Tool != "" && d.Tool != problem.dialogWhat {
				return RemoteOpenDialog{}, false
			}
			return d, true
		}
		seatMatches = append(seatMatches, d)
	}
	if len(seatMatches) != 1 {
		return RemoteOpenDialog{}, false
	}
	if problem.dialogWhat != "" && seatMatches[0].Tool != "" && seatMatches[0].Tool != problem.dialogWhat {
		return RemoteOpenDialog{}, false
	}
	return seatMatches[0], true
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
