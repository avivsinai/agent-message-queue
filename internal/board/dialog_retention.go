package board

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/thread"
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
		if lost.IsZero() || !old.RetainedDialog {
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

// keepDialogClearTimes runs after retention, so a lost marker without later
// activity still reads unconfirmed here. A read that says none sets the time.
// A complete read that says not_assessed for harness grok also sets it: the
// relay writes a marker only while a prompt is open. A killed relay leaves
// its marker; the wake removes it once that process is gone, and the next
// relay does too. An incomplete Grok not_assessed read cannot prove the
// close, so it drops the clear time: otherwise that reading looks like a
// proven close later and keeps an older time. An absent state, any other
// unassessed state, and a failed or incomplete none carry the time.
//
// A newer prompt can replace a lost or still waiting one in the row, and a seat
// can be missing from a read. The loss then stays on the row, and no clear time
// is set until the seat is active after it.
//
// The read is stamped after doctor ran, so a prompt could open in between: a
// held prompt that is not newer than the clear time voids it. The floor notices
// only a prompt that a commit saw held, so the void always precedes the notice.
func keepDialogClearTimes(previous []RosterEntry, usage *UsageView, next []RosterEntry, observedAt time.Time, complete bool) {
	before := make(map[[2]string]RosterEntry, len(previous))
	for _, seat := range previous {
		before[[2]string{seat.Session, seat.Handle}] = seat
	}
	for i := range next {
		seat := &next[i]
		old, seen := before[[2]string{seat.Session, seat.Handle}]
		seat.DialogClearedAt = old.DialogClearedAt
		lost := old.DialogLostAt
		replaced := dialogHoldsSeat(old.Dialog) && !old.RetainedDialog && dialogHoldsSeat(seat.Dialog) && old.Dialog.OpenedAt != seat.Dialog.OpenedAt
		if !seen || replaced {
			lost = observedAt
		}
		if !seat.RetainedDialog && !lost.IsZero() && !seatActivityAfter(usage, *seat, lost) {
			seat.DialogLostAt = lost
		}
		switch {
		case seat.Dialog == nil:
		case !complete && seat.Dialog.State == "not_assessed" && seat.Dialog.Harness == harness.Grok:
			// This reading is not a close. Keeping an older clear time
			// would let the next complete read treat it as already clear.
			seat.DialogClearedAt = time.Time{}
		case dialogCleared(*seat, complete) && seat.DialogLostAt.IsZero():
			if !old.DialogLostAt.IsZero() || old.DialogClearedAt.IsZero() || old.Dialog == nil || !dialogAlreadyClear(old.Dialog) {
				seat.DialogClearedAt = observedAt
			}
		case dialogHoldsSeat(seat.Dialog) && !deadlineTime(seat.Dialog.OpenedAt).After(seat.DialogClearedAt):
			seat.DialogClearedAt = time.Time{}
		}
	}
}

// dialogCleared reports a read that proves the seat holds no prompt. none is
// that proof for harnesses whose source can be measured idle, including when
// the read is incomplete. For Grok, none is never reported: a complete
// not_assessed read is the close, because the relay writes a marker only
// while a prompt is open. A failed read, or a status other than OK, is not
// complete, so it cannot clear Grok. A status OK read with coverage gaps
// still counts. agy also reads not_assessed with no marker, and past the
// quiet hold while its marker can still exist, so that reading is not a
// close for agy.
func dialogCleared(seat RosterEntry, complete bool) bool {
	if seat.Dialog == nil {
		return false
	}
	if seat.Dialog.State == "none" {
		return true
	}
	return complete && seat.Dialog.State == "not_assessed" && seat.Dialog.Harness == harness.Grok
}

// dialogAlreadyClear reports a previous dialog reading that already proved
// the seat held no prompt. keepDialogClearTimes uses it only to keep the
// first clear time. A zero clear time is still stamped when the current read
// is itself a clear, including after a failed read that left Grok
// not_assessed without recording a time.
func dialogAlreadyClear(d *RosterDialog) bool {
	return d != nil && (d.State == "none" || (d.State == "not_assessed" && d.Harness == harness.Grok))
}

// floorIncidentKey is the context key that carries a dialog notice's
// Problem.Incident, the key the delivery ledger uses.
const floorIncidentKey = "floor_incident"

const floorIncidentMax = 1 << 10

// dialogNoticeEnded reports that the prompt behind a floor notice is proven
// over: a read after it opened found no prompt on the seat, and the seat was
// active after the notice. Anything else keeps the notice open. The message is
// input: only the shape that notifySend writes is accepted.
//
// A missing ledger row or a newer prompt on the seat is not proof: doctor
// reports an open prompt before an older unconfirmed one, and the floor then
// prunes the older incident while its prompt can still wait.
func dialogNoticeEnded(m Message, roster []RosterSession, usage *UsageView) bool {
	incident, _ := m.Context[floorIncidentKey].(string)
	if m.Kind != "status" || m.Subject != floorNoticeSubject(ProblemSeatWaitsOnDialog) || !slices.Contains(m.Labels, "floor") || m.FromProject != "" || m.ContextError != "" || len(incident) > floorIncidentMax {
		return false
	}
	parts, opened, ok := dialogIncidentParts(incident)
	sent, dated := messageTime(m)
	if wait := sent.Sub(opened); !ok || !dated || wait < 0 || wait > thread.DefaultObligationMaxAge {
		return false
	}
	for _, session := range roster {
		for _, seat := range slices.Concat(session.Agents, session.Quiet) {
			if seat.Session == parts[1] && seat.Handle == parts[2] {
				return seat.DialogClearedAt.After(opened) && seatActivityAfter(usage, seat.RosterEntry, sent)
			}
		}
	}
	return false
}

// dialogIncidentParts splits a dialog incident with a known opening time into
// kind, session, handle and opened_at.
func dialogIncidentParts(incident string) ([]string, time.Time, bool) {
	var parts []string
	if err := json.Unmarshal([]byte(incident), &parts); err != nil || len(parts) != 4 || ProblemKind(parts[0]) != ProblemSeatWaitsOnDialog {
		return nil, time.Time{}, false
	}
	opened, err := time.Parse(time.RFC3339, parts[3])
	return parts, opened, err == nil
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
	parts, opened, ok := dialogIncidentParts(entry.Incident)
	if !ok {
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
	PromptID    string
	Root        string
	Handle      string
	Tool        string
	ChannelName string
	AnswerHint  string
}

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
	if channel == "" || hint == "" || !dialog.ValidDialogID(remote.ID) {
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
// and exact lowercase RFC 4122 UUID prompt_id. Missing, unknown, mismatched, or
// ambiguous identities fail closed even when only one dialog is open for that
// seat.
func matchRemoteOpenDialog(dialogs []RemoteOpenDialog, baseRoot string, problem Problem) (RemoteOpenDialog, bool) {
	if len(dialogs) == 0 || baseRoot == "" || problem.ambiguousSession || !validHandle(problem.Handle) {
		return RemoteOpenDialog{}, false
	}
	if !dialog.ValidPromptID(problem.promptID) {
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
	var matches []RemoteOpenDialog
	for _, d := range dialogs {
		if !dialog.ValidDialogID(d.ID) || d.PromptID != problem.promptID || d.Handle != problem.Handle || canonicalBoardPath(d.Root) != wantRoot {
			continue
		}
		if sanitizeRemoteDialogField(d.ChannelName) == "" || sanitizeRemoteDialogField(d.AnswerHint) == "" {
			continue
		}
		if problem.dialogWhat != "" && d.Tool != "" && d.Tool != problem.dialogWhat {
			continue
		}
		matches = append(matches, d)
	}
	if len(matches) != 1 {
		return RemoteOpenDialog{}, false
	}
	return matches[0], true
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
