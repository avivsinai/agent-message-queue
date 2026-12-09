package board

import (
	"os"
)

// fillTeam gives the Team face the same seat facts Coders use. Mission and
// optional body failures stay on their own records rather than invalidating
// unrelated metadata elsewhere in the publication.
func (s Snapshot) fillTeam(m *Model) {
	home, _ := os.UserHomeDir()
	seats := readTeamWithHome(m.Roster, m.Stations, m.Usage, home)
	var members []teamMemberRef
	for _, session := range seats.Sessions {
		for _, seat := range session.Agents {
			members = append(members, teamMemberRef{Session: seat.Session, Handle: seat.Handle, Role: seat.Role})
		}
	}
	out := TeamViewPage{Sessions: make([]TeamSessionPage, 0, len(seats.Sessions))}
	for _, group := range seats.Sessions {
		// The reference Team face shows team leads and coders. The roster-wide
		// coordinator remains routing evidence, not an extra team member/card.
		var teamSeats []TeamSeat
		for _, seat := range group.Agents {
			if seat.Role == "lead" || seat.Role == "coder" {
				teamSeats = append(teamSeats, seat)
			}
		}
		if len(teamSeats) == 0 {
			continue
		}
		mission, _ := readTeamMission(s.BaseRoot, group.Session)
		conversation := readTeamConversation(s, group.Session, members)
		agents := teamAgentFaces(teamSeats)
		page := TeamSessionPage{
			Session: group.Session, ID: teamSessionID(group.Session), Name: SessionLabel(group.Session),
			RepoKey: mission.RepoKey, Created: mission.Created, Agents: agents, Mission: mission, Conversation: conversation,
		}
		if conversation.LeadCount == 1 {
			for i := range page.Agents {
				if page.Agents[i].Role == "lead" && page.Agents[i].Handle == conversation.Lead {
					page.LeadSession = &page.Agents[i]
					break
				}
			}
		}
		out.Sessions = append(out.Sessions, page)
	}
	m.TeamPage = out
}

func teamViewFields(m Model) map[string]any {
	sessions := m.TeamPage.Sessions
	if sessions == nil {
		sessions = []TeamSessionPage{}
	}
	return map[string]any{"teams": sessions}
}
