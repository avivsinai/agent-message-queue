package board

import (
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/presence"
)

var teamPageFuncs = template.FuncMap{
	"teamTime":       teamViewTime,
	"teamFacts":      teamSessionFacts,
	"teamCoderCount": teamCoderCount,
	"teamMessages":   func(count int) string { return teamCountLabel(count, "message") },
	"teamThreads":    func(count int) string { return teamCountLabel(count, "AMQ thread") },
	"teamTimeline":   func(conversation TeamConversation) []TeamTimelineEntry { return conversation.events },
}

// TeamViewPage presents declared session facts. Its machine face keeps raw
// roles, models, safe paths, states, and timestamps; display-only labels,
// glyphs, and the duplicate header-seat pointer stay out of that projection.
type TeamViewPage struct {
	Sessions []TeamSessionPage `json:"sessions"`
}

type TeamSessionPage struct {
	Session         string           `json:"session"`
	ID              string           `json:"id"`
	Name            string           `json:"name"`
	Repo            string           `json:"repo,omitempty"`
	Created         string           `json:"created,omitempty"`
	RecordReadError bool             `json:"record_read_error,omitempty"`
	LeadSession     *teamAgentFace   `json:"-"`
	Agents          []teamAgentFace  `json:"agents"`
	Mission         *TeamQuote       `json:"mission,omitempty"`
	Conversation    TeamConversation `json:"conversation"`
}

type teamAgentFace struct {
	Handle    string                 `json:"handle"`
	Role      string                 `json:"role"`
	RoleLabel string                 `json:"-"`
	Directory string                 `json:"cwd"`
	Model     string                 `json:"model"`
	Harness   string                 `json:"harness,omitempty"`
	State     string                 `json:"state"`
	StateWord string                 `json:"-"`
	Glyph     string                 `json:"-"`
	Why       string                 `json:"state_why,omitempty"`
	Activity  *presence.HookActivity `json:"activity,omitempty"`
	Spend     *Usage                 `json:"spend,omitempty"`
}

// HasView reports whether the current page renders the named view. It
// guards links that are useful only when the destination exists.
func (p *pageData) HasView(id string) bool {
	for _, group := range [][]viewLink{p.PrimaryNav, p.SecondaryNav} {
		for _, view := range group {
			if view.ID == id {
				return true
			}
		}
	}
	return false
}

func teamSessionID(session string) string {
	if session == "" {
		return "team--base"
	}
	return "team--" + session
}

func teamIdentityLabel(handle, status string, count int) string {
	switch status {
	case "recorded":
		return handle
	case "ambiguous":
		return fmt.Sprintf("ambiguous (%d declared)", count)
	default:
		return "not recorded"
	}
}

func teamRoleLabel(role string) string {
	switch role {
	case "lead":
		return "Team lead"
	case "coder":
		return "Coder"
	case "":
		return "Role not recorded"
	default:
		return strings.ReplaceAll(clean(role), "_", " ")
	}
}

func teamAgentFaces(seats []TeamSeat) []teamAgentFace {
	faces := make([]teamAgentFace, 0, len(seats))
	for _, seat := range seats {
		faces = append(faces, teamAgentFace{
			Handle: seat.Handle, Role: seat.Role, RoleLabel: teamRoleLabel(seat.Role),
			Directory: seat.Cwd, Model: seat.Model, Harness: seat.Harness,
			State: string(seat.State), StateWord: seat.State.Title(), Glyph: seat.State.Glyph(),
			Why: seat.StateWhy, Activity: seat.Activity, Spend: seat.Spend,
		})
	}
	return faces
}

func teamSessionFacts(session TeamSessionPage) string {
	created := ""
	if session.Created != "" {
		if at, err := time.Parse(time.RFC3339Nano, session.Created); err == nil {
			created = at.Local().Format("2 Jan 2006")
		}
	}
	return strings.Join([]string{
		"Repo " + teamOptionalFact(session.Repo, false),
		"Team lead " + teamIdentityLabel(session.Conversation.Lead, session.Conversation.LeadStatus, session.Conversation.LeadCount),
		teamCountLabel(teamCoderCount(session.Agents), "coder"),
		"General lead " + teamIdentityLabel(session.Conversation.Coordinator, session.Conversation.CoordinatorStatus, session.Conversation.CoordinatorCount),
		"open since " + teamOptionalFact(created, session.RecordReadError),
	}, " · ")
}

func teamOptionalFact(value string, readError bool) string {
	if readError {
		return "unavailable"
	}
	if value == "" {
		return "not recorded"
	}
	return clean(value)
}

func teamCountLabel(count int, word string) string {
	if count == 1 {
		return fmt.Sprintf("%d %s", count, word)
	}
	return fmt.Sprintf("%d %ss", count, word)
}

func teamViewTime(value string) string {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return "not recorded"
	}
	return at.Local().Format("2 Jan 2006, 15:04")
}

func (conversation TeamConversation) ReportIncomplete() bool {
	if conversation.Lead == "" || conversation.Coordinator == "" {
		return false
	}
	return conversation.threadCut(conversation.Lead, conversation.Coordinator)
}

func writeTeam(b *strings.Builder, view TeamViewPage) {
	b.WriteString("\n== Team ==\n")
	if len(view.Sessions) == 0 {
		b.WriteString("No team with a declared lead or coder was found.\n")
		return
	}
	for _, session := range view.Sessions {
		fmt.Fprintf(b, "\n%s (/team#%s)\n", session.Name, session.ID)
		fmt.Fprintf(b, "  %s\n", teamSessionFacts(session))
		b.WriteString("  Mission: not in the team record\n")
		if session.Mission != nil {
			fmt.Fprintf(b, "  %s %s\n", session.Conversation.MissionLabel(), session.Mission.Message.When())
			fmt.Fprintf(b, "  %s\n", session.Mission.Text)
		} else {
			b.WriteString("  The lead has sent the team lead no message yet.\n")
		}
		if report := session.Conversation.LastReport; report != nil {
			fmt.Fprintf(b, "  Last report: %s (%s, %s)\n", report.Text, report.Message.From, report.Message.Created)
		} else if session.Conversation.ReportIncomplete() {
			b.WriteString("  Last report: none in the displayed messages\n")
		} else {
			b.WriteString("  Last report: none yet\n")
		}
		b.WriteString("  Agents\n")
		for _, agent := range session.Agents {
			parts := []string{clean(agent.Handle), agent.RoleLabel}
			if agent.Directory != "" {
				parts = append(parts, "folder "+agent.Directory)
			}
			if agent.Model != "" {
				parts = append(parts, "model "+agent.Model)
			}
			parts = append(parts, agent.StateWord, agent.State)
			fmt.Fprintf(b, "    %s\n", strings.Join(parts, " · "))
		}
		fmt.Fprintf(b, "  Conversation: %s from %s, oldest first\n", teamCountLabel(len(session.Conversation.Messages), "message"), teamCountLabel(len(session.Conversation.Threads), "AMQ thread"))
		if session.Conversation.BodyReadError {
			b.WriteString("  Some message bodies could not be verified; metadata remains available.\n")
		}
		for _, thread := range session.Conversation.Threads {
			if thread.Cut && thread.Read > 0 {
				fmt.Fprintf(b, "  Only the newest %d messages between %s are shown.\n", thread.Read, strings.Join(thread.Between, " and "))
			}
		}
		if session.Conversation.QuestionsCut {
			b.WriteString("  Only the newest 50 owner questions per member are shown.\n")
		}
		for _, event := range session.Conversation.events {
			if event.Question != nil {
				question := event.Question
				fmt.Fprintf(b, "    %s · %s asked in the Inbox · %s\n", question.ID, question.By, question.Created)
				fmt.Fprintf(b, "      %s · %s\n", question.Title, question.StateLabel)
				continue
			}
			message := event.Message
			fmt.Fprintf(b, "    %s — %s → %s · %s\n", message.Created, clean(message.From), clean(strings.Join(message.To, ", ")), message.KindLabel())
			if subject := clean(message.Subject); subject != "" {
				fmt.Fprintf(b, "      %s\n", subject)
			}
			if body := clean(message.Body); body != "" {
				fmt.Fprintf(b, "      %s\n", body)
			}
			if message.BodyReadError {
				b.WriteString("      Message body unavailable; metadata remains.\n")
			}
			if message.BodyCut {
				b.WriteString("      The body is bounded to its first 4,096 characters.\n")
			}
		}
	}
}

func teamCoderCount(agents []teamAgentFace) int {
	count := 0
	for _, agent := range agents {
		if agent.Role == "coder" {
			count++
		}
	}
	return count
}
