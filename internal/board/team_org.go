package board

import (
	"slices"
	"strconv"
	"strings"
)

// TeamOrgPage is the read-only chart projection of the already joined Team
// page. It is nil when there are no open team records or unreadable entries.
type TeamOrgPage struct {
	Teams []TeamOrgTeam `json:"teams"`
}

type TeamOrgTeam struct {
	Session         string        `json:"session"`
	Name            string        `json:"name"`
	RecordReadError bool          `json:"record_read_error,omitempty"`
	Root            *TeamOrgNode  `json:"root,omitempty"`
	CoordinatorNote string        `json:"coordinator_note,omitempty"`
	Leads           []TeamOrgNode `json:"leads,omitempty"`
	Consultants     []TeamOrgNode `json:"consultants,omitempty"`
	Coders          []TeamOrgNode `json:"coders,omitempty"`
}

type TeamOrgNode struct {
	Session      string `json:"session"`
	Handle       string `json:"handle"`
	Model        string `json:"model,omitempty"`
	State        string `json:"state"`
	StateWord    string `json:"state_word"`
	WaitingCount int    `json:"waiting_count"`
	Target       string `json:"target,omitempty"`
}

type teamOrgSeatKey struct {
	session string
	handle  string
}

type teamOrgIndex struct {
	stations     map[teamOrgSeatKey]Station
	coordinators map[string][]RosterAgent
	inbox        map[string]bool
	floor        bool
	inboxView    bool
}

func teamOrgViewEnabled(cfg Config, id string) bool {
	return len(cfg.Pages) == 0 || slices.Contains(cfg.Pages, id)
}

func buildTeamOrg(m Model) *TeamOrgPage {
	if !m.TeamPage.recordsPresent || m.TeamPage.RecordReadError && len(m.TeamPage.Sessions) == 0 {
		return nil
	}
	sessions := openTeamSessions(m.TeamPage.Sessions)
	if len(sessions) == 0 {
		return nil
	}
	index := teamOrgIndex{
		stations:     make(map[teamOrgSeatKey]Station, len(m.Stations)),
		coordinators: map[string][]RosterAgent{},
		inbox:        make(map[string]bool, len(m.Inbox.Items)),
		floor:        teamOrgViewEnabled(m.Config, "floor"),
		inboxView:    teamOrgViewEnabled(m.Config, "inbox"),
	}
	for _, station := range m.Stations {
		index.stations[teamOrgSeatKey{session: station.Session, handle: station.Handle}] = station
	}
	for _, group := range m.Roster {
		for _, agent := range group.Agents {
			if agent.Role == "coordinator" {
				index.coordinators[agent.Handle] = append(index.coordinators[agent.Handle], agent)
			}
		}
	}
	for _, item := range m.Inbox.Items {
		index.inbox[item.ID] = true
	}
	out := &TeamOrgPage{Teams: make([]TeamOrgTeam, 0, len(sessions))}
	for _, session := range sessions {
		team := TeamOrgTeam{
			Session:         session.Session,
			Name:            clean(sessionLabel(session.Session)),
			RecordReadError: session.RecordReadError,
		}
		if session.RecordReadError {
			out.Teams = append(out.Teams, team)
			continue
		}
		for _, agent := range session.Agents {
			node := teamOrgNode(index, session.Session, agent)
			switch {
			case agent.Role == "consultant":
				team.Consultants = append(team.Consultants, node)
			case agent.Role == "lead":
				team.Leads = append(team.Leads, node)
			default:
				team.Coders = append(team.Coders, node)
			}
		}
		team.Root = teamOrgRoot(index, session)
		if team.Root == nil {
			team.CoordinatorNote = "no coordinator recorded"
		}
		out.Teams = append(out.Teams, team)
	}
	return out
}

func teamOrgRoot(index teamOrgIndex, session TeamSessionPage) *TeamOrgNode {
	conversation := session.Conversation
	if conversation.CoordinatorStatus != "recorded" || conversation.Coordinator == "" {
		return nil
	}
	candidates := index.coordinators[conversation.Coordinator]
	if len(candidates) != 1 {
		return nil
	}
	agent := candidates[0]
	key := teamOrgSeatKey{session: agent.Session, handle: agent.Handle}
	station, ok := index.stations[key]
	state := StationOff
	why := "no recent seat evidence"
	if ok {
		state = station.State
		why = station.StateWhy
	}
	seat := TeamSeat{
		Session: agent.Session, Handle: agent.Handle, Role: agent.Role,
		Model: agent.Model, Harness: agent.Harness, State: state, StateWhy: why,
	}
	if ok {
		seat.Activity = station.HookActivity
	}
	faces := teamAgentFaces([]TeamSeat{seat})
	if len(faces) != 1 {
		return nil
	}
	face := faces[0]
	for _, question := range conversation.Questions {
		if question.Waiting && question.By == agent.Handle && question.FromSession == agent.Session {
			face.Waiting = append(face.Waiting, question)
		}
	}
	node := teamOrgNodeFromFace(index, agent.Session, face)
	return &node
}

func teamOrgNode(index teamOrgIndex, session string, agent teamAgentFace) TeamOrgNode {
	return teamOrgNodeFromFace(index, session, agent)
}

func teamOrgNodeFromFace(index teamOrgIndex, session string, face teamAgentFace) TeamOrgNode {
	node := TeamOrgNode{
		Session: session, Handle: clean(face.Handle), Model: clean(face.Model),
		State: string(face.State), StateWord: teamAgentStateWord(face),
		WaitingCount: len(face.Waiting),
	}
	if face.Waiting != nil {
		node.State = "waits"
	}
	if index.inboxView {
		for _, question := range face.Waiting {
			if index.inbox[question.ID] {
				node.Target = inboxAnchor(question.ID)
				break
			}
		}
	}
	if node.Target == "" && index.floor {
		if _, ok := index.stations[teamOrgSeatKey{session: session, handle: face.Handle}]; ok {
			node.Target = stationPlateID(session, face.Handle)
		}
	}
	return node
}

func writeTeamOrg(b *strings.Builder, org *TeamOrgPage) {
	if org == nil {
		return
	}
	b.WriteString("  Team chart\n")
	for _, team := range org.Teams {
		b.WriteString("    ")
		b.WriteString(clean(team.Name))
		if team.Session != "" {
			b.WriteString(" (#team/")
			b.WriteString(team.Session)
			b.WriteString(")")
		}
		b.WriteString("\n")
		if team.RecordReadError {
			b.WriteString("      record could not be read; hierarchy unavailable\n")
			continue
		}
		if team.Root != nil {
			writeTeamOrgNode(b, "coordinator", *team.Root)
		} else {
			b.WriteString("      coordinator: no coordinator recorded\n")
		}
		for _, lead := range team.Leads {
			writeTeamOrgNode(b, "lead", lead)
		}
		for _, consultant := range team.Consultants {
			writeTeamOrgNode(b, "consultant", consultant)
		}
		for _, coder := range team.Coders {
			writeTeamOrgNode(b, "coder", coder)
		}
	}
}

func writeTeamOrgNode(b *strings.Builder, role string, node TeamOrgNode) {
	b.WriteString("      ")
	b.WriteString(role)
	b.WriteString(": ")
	b.WriteString(clean(node.Handle))
	b.WriteString(" · ")
	if node.Model == "" {
		b.WriteString("model not recorded")
	} else {
		b.WriteString(clean(node.Model))
	}
	b.WriteString(" — ")
	b.WriteString(node.StateWord)
	b.WriteString(" — ")
	b.WriteString(strconv.Itoa(node.WaitingCount))
	b.WriteString(" questions\n")
}
