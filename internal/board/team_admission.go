package board

import (
	"path/filepath"

	usagefacts "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/execidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

var (
	listCurrentExecRecords = execidentity.ListCurrent
	inspectTeamExecHolder  = launch.InspectHolder
)

type teamAdmission struct {
	sessions         map[string]bool
	launched         map[string]bool
	launchUnreadable map[string]bool
	coopExec         map[string]bool
	coopExecSeats    map[usagefacts.RosterKey]bool
}

// readTeamAdmission is the single admission decision used by publication and
// live-cache validation. Coop process liveness is deliberately re-read.
func readTeamAdmission(baseRoot string, roster []RosterSession, records map[string]teamRecordFacts) teamAdmission {
	launched, unreadable := launchTicketSessions(baseRoot, roster)
	coopExec, coopExecSeats := coopExecAdmission(baseRoot, roster)
	admission := teamAdmission{
		sessions: teamRecordSessions(roster, records), launched: launched,
		launchUnreadable: unreadable, coopExec: coopExec, coopExecSeats: coopExecSeats,
	}
	for session := range launched {
		admission.sessions[session] = true
	}
	for session := range unreadable {
		admission.sessions[session] = true
	}
	for session := range coopExec {
		admission.sessions[session] = true
	}
	return admission
}

func (a teamAdmission) rosterOnly(session string, recorded bool) bool {
	return !recorded && !a.launched[session] && !a.coopExec[session]
}

// coopExecAdmission requires one exact current live process for a session.
// Once admitted, fillTeam retains every roster seat; seats without their own
// live record are marked not measured rather than dropped.
func coopExecAdmission(baseRoot string, roster []RosterSession) (map[string]bool, map[usagefacts.RosterKey]bool) {
	sessions := make(map[string]bool)
	seats := make(map[usagefacts.RosterKey]bool)
	entries, err := listCurrentExecRecords()
	if err != nil || len(entries) == 0 || baseRoot == "" {
		return sessions, seats
	}
	baseID, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		return sessions, seats
	}
	for _, group := range roster {
		if group.Session == "" || fsq.ValidateHandle(group.Session) != nil {
			continue
		}
		handles := make(map[string]bool)
		for _, agent := range append(append([]RosterAgent(nil), group.Agents...), group.Quiet...) {
			if !agent.Human && agent.Role != "coordinator" {
				handles[agent.Handle] = true
			}
		}
		if len(handles) == 0 {
			continue
		}
		rootPath := filepath.Join(baseRoot, group.Session)
		rootID, err := fsq.StableTreeIdentity(rootPath)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			record := entry.Record
			if !entry.Current || record.Session != group.Session || !handles[record.Me] ||
				!sameTeamRoot(record.BaseRoot, baseRoot) || !fsq.SamePersistedTreeIdentity(record.BaseRootID, baseID) ||
				!sameTeamRoot(record.Root, rootPath) || !fsq.SamePersistedTreeIdentity(record.RootID, rootID) {
				continue
			}
			state, _ := inspectTeamExecHolder(record.Holder)
			if state != launch.LeaseValid {
				continue
			}
			sessions[group.Session] = true
			seats[usagefacts.RosterKey{Session: record.Session, Handle: record.Me}] = true
		}
	}
	return sessions, seats
}

func sameTeamRoot(left, right string) bool {
	leftCanonical, leftErr := filepath.EvalSymlinks(left)
	rightCanonical, rightErr := filepath.EvalSymlinks(right)
	return leftErr == nil && rightErr == nil && leftCanonical == rightCanonical
}
