package board

import (
	"os"
	"path/filepath"
	"strings"
)

// fillTeam gives the Team face the same seat facts Coders use. Mission comes
// from the verified conversation; optional record and body failures stay local.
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
		record, _ := readTeamRecord(s.BaseRoot, group.Session)
		conversation := readTeamConversation(s, group.Session, members, m.Asks)
		agents := teamAgentFaces(teamSeats)
		page := TeamSessionPage{
			Session: group.Session, ID: teamSessionID(group.Session), Name: SessionLabel(group.Session),
			Repo: teamRepoLabel(m.Project, s.BaseRoot), Created: record.Created, RecordReadError: record.ReadError,
			Agents: agents, Mission: conversation.Mission, Conversation: conversation,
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

func teamRepoLabel(project, root string) string {
	if name := strings.TrimSpace(project); name != "" {
		return clean(name)
	}
	if root == "" {
		return ""
	}
	base := filepath.Base(filepath.Clean(root))
	if base == "." || base == string(filepath.Separator) {
		return ""
	}
	return clean(base)
}

func teamViewFields(m Model) map[string]any {
	sessions := m.TeamPage.Sessions
	if sessions == nil {
		sessions = []TeamSessionPage{}
	}
	return map[string]any{"teams": sessions}
}
