package board

import (
	"errors"
	"path/filepath"
	"slices"

	usagefacts "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type execRecordReader func([]harnessidentity.ExecCurrentRoot) ([]harnessidentity.ExecEntry, error)
type execHolderInspector func(launch.HolderIdentity) (launch.LeaseState, string)

type teamAdmission struct {
	sessions            map[string]bool
	launched            map[string]bool
	launchUnreadable    map[string]bool
	coopExec            map[string]bool
	coopExecSeats       map[usagefacts.RosterKey]bool
	execStoreUnreadable string
}

// readTeamAdmission is the single admission decision used by publication and
// live-cache validation. Coop process liveness is deliberately re-read.
func readTeamAdmission(baseRoot, baseRootInput string, roster []RosterSession, records map[string]teamRecordFacts) teamAdmission {
	return readTeamAdmissionWithSources(baseRoot, baseRootInput, roster, records, harnessidentity.ExecListCurrentFor, launch.InspectHolder)
}

func readTeamAdmissionWithSources(baseRoot, baseRootInput string, roster []RosterSession, records map[string]teamRecordFacts, read execRecordReader, inspect execHolderInspector) teamAdmission {
	launched, unreadable := launchTicketSessions(baseRoot, roster)
	coopExec, coopExecSeats, execStoreUnreadable := coopExecAdmission(baseRoot, baseRootInput, roster, read, inspect)
	admission := teamAdmission{
		sessions: teamRecordSessions(roster, records), launched: launched,
		launchUnreadable: unreadable, coopExec: coopExec, coopExecSeats: coopExecSeats, execStoreUnreadable: execStoreUnreadable,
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
	if namedRosterSession(roster) {
		delete(admission.sessions, "")
	}
	return admission
}

// namedRosterSession reports whether the project has named sessions. Then a
// base-root mailbox is a compatibility mailbox, not a team.
func namedRosterSession(roster []RosterSession) bool {
	return slices.ContainsFunc(roster, func(group RosterSession) bool { return group.Session != "" })
}

func (a teamAdmission) rosterOnly(session string, recorded bool) bool {
	return !recorded && !a.launched[session] && !a.coopExec[session]
}

func (a teamAdmission) coopOnly(session string, recorded bool) bool {
	return !recorded && !a.launched[session] && !a.launchUnreadable[session] && a.coopExec[session]
}

// coopExecAdmission requires one exact current live process for a session.
// Once admitted, fillTeam retains every roster seat; seats without their own
// live record are marked not measured rather than dropped.
func coopExecAdmission(baseRoot, baseRootInput string, roster []RosterSession, read execRecordReader, inspect execHolderInspector) (map[string]bool, map[usagefacts.RosterKey]bool, string) {
	sessions := make(map[string]bool)
	seats := make(map[usagefacts.RosterKey]bool)
	storeUnreadable := ""
	if baseRoot == "" {
		return sessions, seats, storeUnreadable
	}
	baseSpellings := []string{baseRoot}
	addBaseSpelling := func(path string) {
		if path == "" {
			return
		}
		for _, existing := range baseSpellings {
			if existing == path {
				return
			}
		}
		baseSpellings = append(baseSpellings, path)
	}
	addBaseSpelling(baseRootInput)
	if resolved, err := filepath.EvalSymlinks(baseRoot); err == nil {
		if absolute, err := filepath.Abs(resolved); err == nil {
			addBaseSpelling(absolute)
		}
	}
	baseID, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		return sessions, seats, storeUnreadable
	}
	type rosterRoot struct {
		session, path, id string
		handles           map[string]bool
	}
	var roots []rosterRoot
	var selectors []harnessidentity.ExecCurrentRoot
	for _, group := range roster {
		if group.Session == "" || fsq.ValidateHandle(group.Session) != nil {
			continue
		}
		handles := make(map[string]bool)
		var names []string
		for _, agent := range append(append([]RosterAgent(nil), group.Agents...), group.Quiet...) {
			if !agent.Human && agent.Role != "coordinator" && !handles[agent.Handle] {
				handles[agent.Handle] = true
				names = append(names, agent.Handle)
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
		roots = append(roots, rosterRoot{session: group.Session, path: rootPath, id: rootID, handles: handles})
		for _, spelling := range baseSpellings {
			selectors = append(selectors, harnessidentity.ExecCurrentRoot{Root: filepath.Join(spelling, group.Session), RootID: rootID, Handles: names})
		}
	}
	entries, err := read(selectors)
	if err != nil {
		var readErr *harnessidentity.ExecReadError
		if errors.As(err, &readErr) && readErr.Kind != "" {
			storeUnreadable = readErr.Kind
		} else {
			storeUnreadable = "store"
		}
	}
	for _, group := range roots {
		for _, entry := range entries {
			record := entry.Record
			if !entry.Current || record.Session != group.session || !group.handles[record.Me] ||
				!sameTeamRoot(record.BaseRoot, baseRoot) || !fsq.SamePersistedTreeIdentity(record.BaseRootID, baseID) ||
				!sameTeamRoot(record.Root, group.path) || !fsq.SamePersistedTreeIdentity(record.RootID, group.id) {
				continue
			}
			state, _ := inspect(record.Holder)
			if state == launch.LeaseUnverified && storeUnreadable == "" {
				storeUnreadable = "process"
			}
			if state != launch.LeaseValid {
				continue
			}
			sessions[group.session] = true
			seats[usagefacts.RosterKey{Session: record.Session, Handle: record.Me}] = true
		}
	}
	return sessions, seats, storeUnreadable
}

func sameTeamRoot(left, right string) bool {
	leftCanonical, leftErr := filepath.EvalSymlinks(left)
	rightCanonical, rightErr := filepath.EvalSymlinks(right)
	return leftErr == nil && rightErr == nil && leftCanonical == rightCanonical
}
