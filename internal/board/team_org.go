package board

import (
	"fmt"
	"slices"
	"strings"
)

// TeamOrgPage is the read-only chart projection of the already joined Team
// page. It is nil when no open or unreadable team records remain.
type TeamOrgPage struct {
	Root            *TeamOrgNode  `json:"root,omitempty"`
	CoordinatorNote string        `json:"coordinator_note,omitempty"`
	QuestionNote    string        `json:"question_note,omitempty"`
	Teams           []TeamOrgTeam `json:"teams"`
}

type TeamOrgTeam struct {
	Session         string        `json:"session"`
	Name            string        `json:"name"`
	RecordReadError bool          `json:"record_read_error,omitempty"`
	LeadNote        string        `json:"lead_note,omitempty"`
	SeatNote        string        `json:"seat_note,omitempty"`
	Leads           []TeamOrgNode `json:"leads,omitempty"`
	Consultants     []TeamOrgNode `json:"consultants,omitempty"`
	Coders          []TeamOrgNode `json:"coders,omitempty"`
	Others          []TeamOrgNode `json:"others,omitempty"`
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
	inboxItems   map[string]OwnerItem
	inboxLinks   map[string]string
	questions    map[teamOrgSeatKey][]TeamOwnerQuestion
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
		inboxItems:   make(map[string]OwnerItem, len(m.Inbox.Items)),
		inboxLinks:   make(map[string]string, len(m.Inbox.Items)),
		questions:    map[teamOrgSeatKey][]TeamOwnerQuestion{},
		floor:        teamOrgViewEnabled(m.Config, "floor"),
		inboxView:    teamOrgViewEnabled(m.Config, "inbox"),
	}
	for _, station := range m.Stations {
		index.stations[teamOrgSeatKey{session: station.Session, handle: station.Handle}] = station
	}
	for _, group := range m.Roster {
		for _, agents := range [][]RosterAgent{group.Agents, group.Quiet} {
			for _, agent := range agents {
				if !agent.Human && agent.Role == "coordinator" {
					index.coordinators[agent.Handle] = append(index.coordinators[agent.Handle], agent)
				}
			}
		}
	}
	inbox := buildInboxPage(m.Inbox, m.GeneratedAt)
	for _, item := range m.Inbox.Items {
		index.inboxItems[item.ID] = item
		index.inboxLinks[item.ID] = inbox.link(item.ID)
	}
	// Inbox membership owns the waiting decision. Asks supply only the exact
	// requester identity, so a shared handle cannot copy a wait across seats.
	for _, ask := range m.Asks {
		item, waiting := index.inboxItems[ask.Key]
		if !waiting || item.Kind != "question" || ask.From.Project != "" {
			continue
		}
		key := teamOrgSeatKey{session: ask.From.Session, handle: ask.From.Handle}
		index.questions[key] = append(index.questions[key], TeamOwnerQuestion{
			ID: ask.Key, Title: item.Title, By: ask.From.Handle, FromSession: ask.From.Session, Waiting: true,
		})
	}
	out := &TeamOrgPage{Teams: make([]TeamOrgTeam, 0, len(sessions))}
	for _, session := range sessions {
		if len(session.QuestionErrors) > 0 {
			out.QuestionNote = "Questions could not be fully read."
			break
		}
	}
	out.Root, out.CoordinatorNote = teamOrgCoordinator(index, sessions)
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
			node := teamOrgNodeFromFace(index, session.Session, agent)
			switch agent.Role {
			case "consultant":
				team.Consultants = append(team.Consultants, node)
			case "lead":
				team.Leads = append(team.Leads, node)
			default:
				if teamCoder(agent.Role) {
					team.Coders = append(team.Coders, node)
				} else {
					team.Others = append(team.Others, node)
				}
			}
		}
		switch {
		case session.Conversation.LeadStatus == "ambiguous" || session.Conversation.LeadCount > 1 || len(team.Leads) > 1:
			count := max(session.Conversation.LeadCount, len(team.Leads))
			team.LeadNote = fmt.Sprintf("%d leads: ambiguous", count)
		case len(team.Leads) == 0:
			team.LeadNote = "no lead recorded"
		}
		if len(session.Agents) == 0 {
			team.SeatNote = "no seats"
		}
		out.Teams = append(out.Teams, team)
	}
	return out
}

func teamOrgCoordinator(index teamOrgIndex, sessions []TeamSessionPage) (*TeamOrgNode, string) {
	var root *TeamOrgNode
	for _, session := range sessions {
		conversation := session.Conversation
		if session.RecordReadError {
			continue
		}
		if conversation.CoordinatorStatus == "ambiguous" || conversation.CoordinatorCount > 1 {
			if conversation.CoordinatorCount > 0 {
				return nil, fmt.Sprintf("%d coordinators recorded", conversation.CoordinatorCount)
			}
			return nil, "coordinators: ambiguous"
		}
		if conversation.CoordinatorStatus != "recorded" || conversation.Coordinator == "" {
			continue
		}
		candidate := teamOrgRoot(index, conversation)
		if candidate == nil {
			return nil, "coordinator identity is ambiguous"
		}
		if root != nil && (root.Session != candidate.Session || root.Handle != candidate.Handle) {
			return nil, "2 coordinators recorded"
		}
		if root == nil {
			root = candidate
		}
	}
	if root == nil {
		return nil, "no coordinator recorded"
	}
	return root, ""
}

func teamOrgRoot(index teamOrgIndex, conversation TeamConversation) *TeamOrgNode {
	candidates := index.coordinators[conversation.Coordinator]
	if len(candidates) != 1 {
		return nil
	}
	agent := candidates[0]
	key := teamOrgSeatKey{session: agent.Session, handle: agent.Handle}
	station, ok := index.stations[key]
	state := StationUnknown
	why := "no seat evidence recorded"
	if ok {
		state = station.State
		why = station.StateWhy
		if state == "" {
			state = StationUnknown
		}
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
	face.Waiting = append(face.Waiting, index.questions[key]...)
	node := teamOrgNodeFromFace(index, agent.Session, face)
	return &node
}

func teamOrgNodeFromFace(index teamOrgIndex, session string, face teamAgentFace) TeamOrgNode {
	node := TeamOrgNode{
		Session: session, Handle: clean(face.Handle), Model: clean(face.Model),
		State: string(face.State), StateWord: teamAgentStateWord(face),
		WaitingCount: len(face.Waiting),
	}
	if len(face.Waiting) > 0 {
		node.State = "waits"
	}
	if index.inboxView {
		for _, question := range face.Waiting {
			key := question.key
			if key == "" {
				key = question.ID
			}
			if target, ok := index.inboxLinks[key]; ok {
				node.Target = target
				break
			}
		}
	}
	if len(face.Waiting) == 0 && index.floor {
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
	if org.Root != nil {
		writeTeamOrgNode(b, "coordinator", *org.Root)
	} else {
		b.WriteString("      coordinator: ")
		b.WriteString(org.CoordinatorNote)
		b.WriteString("\n")
	}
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
		if team.LeadNote != "" {
			b.WriteString("      ")
			b.WriteString(team.LeadNote)
			b.WriteString("\n")
		}
		if team.SeatNote != "" {
			b.WriteString("      ")
			b.WriteString(team.SeatNote)
			b.WriteString("\n")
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
		for _, other := range team.Others {
			writeTeamOrgNode(b, "role not declared", other)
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
	b.WriteString(teamCountLabel(node.WaitingCount, "question"))
	b.WriteString("\n")
}
