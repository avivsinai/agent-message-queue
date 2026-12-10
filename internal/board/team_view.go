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
	// A coordinator outside a team belongs to Not on a team, not a member
	// card. Preserve its declared role for conversation and Mission routing.
	for _, group := range m.Roster {
		for _, agent := range append(append([]RosterAgent(nil), group.Agents...), group.Quiet...) {
			if !agent.Human && agent.Role == "coordinator" {
				members = append(members, teamMemberRef{Session: agent.Session, Handle: agent.Handle, Role: agent.Role})
			}
		}
	}
	out := TeamViewPage{Sessions: make([]TeamSessionPage, 0, len(seats.Sessions))}
	records, err := readTeamRecords(s.BaseRoot)
	if err != nil {
		out.RecordReadError = true
		m.TeamPage = out
		return
	}
	for _, group := range seats.Sessions {
		// The shared seat projection owns member classification. A coordinator
		// remains routing evidence, not an extra team member or coder card.
		var teamSeats []TeamSeat
		for _, seat := range group.Agents {
			if seat.Role != "coordinator" {
				teamSeats = append(teamSeats, seat)
			}
		}
		if len(teamSeats) == 0 {
			continue
		}
		record, hasRecord := records[group.Session]
		if hasRecord && record.closed {
			continue
		}
		conversation := readTeamConversation(s, group.Session, members, m.Asks)
		agents := teamAgentFaces(teamSeats)
		for i := range agents {
			for _, question := range conversation.Questions {
				if question.By == agents[i].Handle && question.Waiting {
					agents[i].Waiting = append(agents[i].Waiting, question)
				}
			}
		}
		repo := teamRepoLabel(m.Project, s.BaseRoot)
		if hasRecord && !record.unreadable {
			repo = record.repo
		}
		page := TeamSessionPage{
			Session: group.Session, ID: teamSessionID(group.Session), Name: SessionLabel(group.Session),
			Repo: repo, Created: record.created, RecordReadError: record.unreadable,
			Agents: agents, Mission: conversation.Mission, Conversation: conversation,
		}
		fillTeamReadErrors(&page, m.Sources, conversation.BodyReadError, s.BaseRoot, home)
		if !record.unreadable && conversation.LeadCount == 1 {
			for i := range page.Agents {
				if page.Agents[i].Role == "lead" && page.Agents[i].Handle == conversation.Lead {
					page.LeadSession = &page.Agents[i]
					if group.Session != "" {
						page.OwnerSendSession, page.OwnerSendHandle = group.Session, conversation.Lead
					}
					break
				}
			}
		}
		out.Sessions = append(out.Sessions, page)
	}
	m.TeamPage = out
}

// teamReadFailure refuses an unavailable tool that was never read. A
// degraded or explicitly failed read retains that source's own detail.
func teamReadFailure(source SourceView) bool {
	return source.Status == StatusDegraded || source.ReadFailed
}

func teamSafeErrorDetail(detail, baseRoot, home string) string {
	detail = clean(detail)
	if baseRoot != "" {
		detail = strings.ReplaceAll(detail, baseRoot, "[project root]")
	}
	if home != "" && home != string(filepath.Separator) {
		detail = strings.ReplaceAll(detail, home, "~")
	}
	detail = teamMaskText(detail)
	detail, _ = teamClipRunes(detail, 600)
	return detail
}

func teamSourceErrors(sources []SourceView, names map[string]bool, baseRoot, home string) []string {
	var errors []string
	for _, source := range sources {
		if !names[source.Name] || !teamReadFailure(source) {
			continue
		}
		detail := source.Detail
		if detail == "" {
			detail = source.Coverage.Detail
		}
		if detail = teamSafeErrorDetail(detail, baseRoot, home); detail != "" {
			errors = append(errors, detail)
		}
	}
	return errors
}

// fillTeamReadErrors keeps each reader's detail with its own consequence.
// Hook activity has no separate source status in the model, so it cannot add
// a truthful fourth line or borrow the presence failure as its own.
func fillTeamReadErrors(page *TeamSessionPage, sources []SourceView, bodyReadError bool, baseRoot, home string) {
	page.QuestionErrors = teamSourceErrors(sources, map[string]bool{"amq": true}, baseRoot, home)
	page.ThreadErrors = teamSourceErrors(sources, map[string]bool{"amq-history": true}, baseRoot, home)
	page.PresenceErrors = teamSourceErrors(sources, map[string]bool{"amq": true}, baseRoot, home)
	if bodyReadError {
		page.ThreadErrors = append(page.ThreadErrors, "message evidence could not be verified")
	}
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
