package board

import (
	"cmp"
	"fmt"
	"html/template"
	"net/url"
	"slices"
	"strings"
	"time"

	usagefacts "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

var teamPageFuncs = template.FuncMap{
	"teamTime":       teamViewTime,
	"teamFacts":      teamPageFacts,
	"teamCoderCount": teamCoderCount,
	"teamState":      teamSessionState,
	"teamRole":       teamPageRoleLine,
	"teamAskLine":    func(questions []TeamOwnerQuestion) string { return teamAskLine(questions, false) },
	"teamAgentState": teamAgentPageWord,
	"teamSeatWord":   func(state string) string { return pageSeatWord(state, teamStationWord(StationState(state))) },
	"canRemoveCoder": teamCanRemoveCoder,
	"teamMessages":   func(count int) string { return pluralize(count, "message") },
	"teamThreads":    func(count int) string { return pluralize(count, "AMQ thread") },
	"teamTimeline":   func(conversation TeamConversation) []TeamTimelineEntry { return conversation.events },
	"teamOrgChart":   buildTeamOrgChart,
	"orgChip":        teamOrgChip,
	"ownerSendForm":  newOwnerSendForm,
}

// ownerSendForm is what the owner's message form to one base-root seat
// needs: the seat and the page's text limit.
type ownerSendForm struct {
	Handle, Session, Limit string
	MaxBytes               int
}

func newOwnerSendForm(handle, session string, maxBytes int, limit string) ownerSendForm {
	return ownerSendForm{Handle: handle, Session: session, Limit: limit, MaxBytes: maxBytes}
}

// TeamViewPage presents declared session facts. Its machine face keeps raw
// roles, models, safe paths, states, and timestamps; display-only labels,
// glyphs, and the duplicate header-seat pointer stay out of that projection.
type TeamViewPage struct {
	Org                   *TeamOrgPage      `json:"org,omitempty"`
	Sessions              []TeamSessionPage `json:"sessions"`
	RecordReadError       bool              `json:"record_read_error,omitempty"`
	ModelRequestReadError bool              `json:"model_request_read_error,omitempty"`
	ExecStoreReadError    string            `json:"exec_store_read_error,omitempty"`
	OwnerSeats            []pageStation     `json:"-"`
	// NoChart lists the open teams the page shows that have no chart: no
	// team record, launch ticket or live coop process admits them.
	NoChart            []TeamSessionPage       `json:"-"`
	RemovableWorktrees []pageRemovableWorktree `json:"-"`
	ListRows           []TeamListRow           `json:"-"`
	ListFilters        []TeamListFilter        `json:"-"`
	recordsPresent     bool
	coordinatorLabels  map[teamOrgSeatKey]teamAgentFace
	// ownerWaiting and ownerReviews are what waits for the owner from every
	// seat; the List gives them to the seats on no team.
	ownerWaiting, ownerReviews []TeamOwnerQuestion
	coopExecSeats              map[usagefacts.RosterKey]bool
}

type TeamSessionPage struct {
	Session         string           `json:"session"`
	ID              string           `json:"id"`
	Name            string           `json:"name"`
	Repo            string           `json:"repo,omitempty"`
	Created         string           `json:"created,omitempty"`
	RecordReadError bool             `json:"record_read_error,omitempty"`
	QuestionErrors  []string         `json:"question_errors,omitempty"`
	ThreadErrors    []string         `json:"thread_errors,omitempty"`
	PresenceErrors  []string         `json:"presence_errors,omitempty"`
	LeadSession     *teamAgentFace   `json:"-"`
	Agents          []teamAgentFace  `json:"agents"`
	Mission         *TeamQuote       `json:"mission,omitempty"`
	Conversation    TeamConversation `json:"conversation"`
	// The two recipient fields bind the existing send.handle action. They
	// are present only for a named session with one declared lead.
	OwnerSendSession string `json:"owner_send_session,omitempty"`
	OwnerSendHandle  string `json:"owner_send_handle,omitempty"`

	Closed bool `json:"closed,omitempty"`
	// pageRepo is the repo the page names: the record's repo, else the
	// project folder. Repo keeps the released value for the CLI and JSON.
	pageRepo          string
	rosterOnly        bool
	launchUnreadable  bool
	recordReadNote    string
	sessionLaunchView `json:"-"`
}

type teamAgentFace struct {
	Handle        string                 `json:"handle"`
	Role          string                 `json:"role"`
	RoleLabel     string                 `json:"-"`
	Directory     string                 `json:"cwd"`
	Model         string                 `json:"model"`
	Harness       string                 `json:"harness,omitempty"`
	State         string                 `json:"state"`
	StateWord     string                 `json:"-"`
	Glyph         string                 `json:"-"`
	Why           string                 `json:"state_why,omitempty"`
	Activity      *presence.HookActivity `json:"activity,omitempty"`
	Spend         *Usage                 `json:"spend,omitempty"`
	Waiting       []TeamOwnerQuestion    `json:"-"`
	ModelIDs      []string               `json:"model_ids,omitempty"`
	ObservedModel *ObservedModel         `json:"observed_model,omitempty"`
	ModelRequest  *CoderModelRequest     `json:"model_request,omitempty"`
	ModelChange   *CoderRow              `json:"-"`

	modelDisplay string
	// pageModel is the model in the page's plain words.
	pageModel string
	// reviews are the seat's review requests that wait for the owner. The
	// page counts them with Waiting; the JSON and text do not.
	reviews []TeamOwnerQuestion
}

// PageAsks is everything the seat waits on the owner for, as the page counts
// it: the questions, then the review requests.
func (agent teamAgentFace) PageAsks() []TeamOwnerQuestion {
	return append(slices.Clip(agent.Waiting), agent.reviews...)
}

// PageMission is the mission the page shows: Mission, else the first
// message to a seat of a team with no single lead.
func (page TeamSessionPage) PageMission() *TeamQuote {
	return cmp.Or(page.Mission, page.Conversation.pageMission)
}

func teamSessionID(session string) string {
	if session == "" {
		return "team/base"
	}
	return "team/" + url.PathEscape(session)
}

func teamRoleLabel(role string) string {
	switch role {
	case "lead":
		return "Team lead"
	case "consultant":
		return "Consultant"
	case "":
		return "Unknown"
	default:
		if teamCoder(role) {
			return "Coder"
		}
		return "Unknown"
	}
}

func teamAgentFaces(seats []TeamSeat, now time.Time, freshFor time.Duration) []teamAgentFace {
	faces := make([]teamAgentFace, 0, len(seats))
	for _, seat := range seats {
		seat.Activity = currentHookActivity(seat.Activity, now, freshFor)
		glyph := seat.State.Glyph()
		if seat.State == StationQuiet {
			glyph = "●"
		}
		faces = append(faces, teamAgentFace{
			Handle: seat.Handle, Role: seat.Role, RoleLabel: teamRoleLabel(seat.Role),
			Directory: seat.Cwd, Model: seat.Model, Harness: seat.Harness,
			State: string(seat.State), StateWord: teamStationWord(seat.State), Glyph: glyph,
			Why: seat.StateWhy, Activity: seat.Activity, Spend: seat.Spend,
		})
	}
	return faces
}

func teamSessionFacts(session TeamSessionPage) string {
	return teamFactsLine(session, session.Repo, "team lead ")
}

// teamPageFacts is the team's facts line on the page. It names the project
// folder of a team without a readable record, and the team lead as "Team
// lead: <handle>", so the role and the handle do not run together.
func teamPageFacts(session TeamSessionPage) string {
	return teamFactsLine(session, session.pageRepo, "Team lead: ")
}

func teamFactsLine(session TeamSessionPage, repo, leadLabel string) string {
	created := ""
	if session.Created != "" {
		if at, err := time.Parse(time.RFC3339Nano, session.Created); err == nil {
			created = at.Local().Format("Jan 2, 2006")
		}
	}
	facts := make([]string, 0, 4)
	if repo != "" {
		facts = append(facts, "Repo "+repo)
	}
	if session.Conversation.LeadStatus == "recorded" {
		facts = append(facts, leadLabel+session.Conversation.Lead)
	} else if session.Conversation.LeadCount == 0 {
		facts = append(facts, "no team lead declared")
	} else if session.Conversation.LeadCount > 1 {
		facts = append(facts, "ambiguous team lead")
	}
	facts = append(facts, pluralize(teamCoderCount(session.Agents), "coder"))
	if created != "" && !session.RecordReadError && !session.Closed {
		facts = append(facts, "open since "+created)
	}
	return strings.Join(facts, " · ")
}

func teamViewTime(value string) string {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return "not recorded"
	}
	return at.Local().Format("2 Jan 2006, 15:04")
}

func teamSessionState(session TeamSessionPage) teamAgentFace {
	if session.Conversation.WaitingForOwner || len(session.Conversation.reviews) > 0 {
		return teamAgentFace{State: "waits", StateWord: "waits for you", Glyph: "●"}
	}
	for _, question := range session.Conversation.Questions {
		if question.Waiting {
			return teamAgentFace{State: "waits", StateWord: "waits for you", Glyph: "●"}
		}
	}
	// The page gives a seat with no declared role its own asks, which the
	// conversation holds only in a team with no declared lead.
	for _, agent := range session.Agents {
		if len(agent.PageAsks()) > 0 {
			return teamAgentFace{State: "waits", StateWord: "waits for you", Glyph: "●"}
		}
	}
	if session.LeadSession != nil {
		return *session.LeadSession
	}
	return teamAgentFace{State: string(StationUnknown), StateWord: StationUnknown.Title(), Glyph: StationUnknown.Glyph()}
}

func teamStationWord(state StationState) string {
	switch state {
	case StationQuiet:
		return "idle"
	case StationWorking:
		return "running"
	default:
		return strings.ToLower(state.Title())
	}
}

func teamAgentStateWord(agent teamAgentFace) string {
	if len(agent.Waiting) > 0 {
		return "waits for you"
	}
	return agent.StateWord
}

// pageSeatWord is the page's word for a seat state. A seat the board has no
// report from (not measured, unknown, or a state the page does not know) is
// "no signal" on the chip, summary, list and details alike. The CLI text and
// JSON keep their released words.
func pageSeatWord(state, word string) string {
	if teamOrgChip(state) == "unknown" {
		return "no signal"
	}
	return word
}

func teamAgentPageWord(agent teamAgentFace) string {
	if len(agent.PageAsks()) > 0 {
		return "waits for you"
	}
	return pageSeatWord(agent.State, agent.StateWord)
}

func teamRoleLine(agent teamAgentFace) string {
	label := agent.modelDisplay
	if label == "" && agent.Model != "" {
		label = modelLabelText(agent.Model)
	}
	if label == "" {
		return agent.RoleLabel
	}
	if agent.RoleLabel == "Coder" && label == agent.Model {
		model := label
		if slash := strings.LastIndex(model, "/"); slash >= 0 {
			model = model[slash+1:]
		}
		if model != label {
			return "Coder · " + model + " (" + label + ")"
		}
	}
	return agent.RoleLabel + " · " + label
}

// teamPageRoleLine is the agent's role and model on the page, in plain words.
func teamPageRoleLine(agent teamAgentFace) string {
	if agent.pageModel == "" {
		return agent.RoleLabel
	}
	return agent.RoleLabel + " · " + agent.pageModel
}

// teamAskLine names the first question that waits and how many more wait.
// The terminal view adds the question's message id. The page shows only the
// title: a message id means nothing to the owner there.
func teamAskLine(questions []TeamOwnerQuestion, withID bool) string {
	if len(questions) == 0 {
		return ""
	}
	line := questions[0].Title
	if withID {
		line = questions[0].ID + ": " + line
	}
	if len(questions) > 1 {
		line += fmt.Sprintf(" (and %d more)", len(questions)-1)
	}
	return line
}

func (page TeamSessionPage) RecordFallbackNote() string {
	if page.recordReadNote != "" {
		return page.recordReadNote
	}
	return "record unreadable."
}

func (view TeamViewPage) ExecStoreNotice() string {
	if view.ExecStoreReadError == "" {
		return ""
	}
	return fmt.Sprintf("Some coop teams may be missing: the exec store could not be read (%s).", view.ExecStoreReadError)
}

func writeTeam(b *strings.Builder, view TeamViewPage) {
	view.Sessions = openTeamSessions(view.Sessions)
	b.WriteString("\n== Team ==\n")
	if notice := view.ExecStoreNotice(); notice != "" {
		b.WriteString(notice + "\n")
	}
	if view.RecordReadError {
		b.WriteString("Team records could not be read.\n")
		return
	}
	if len(view.Sessions) == 0 {
		b.WriteString("This is not a team name. Pick a team in the sidebar.\n")
		return
	}
	writeTeamOrg(b, view.Org)
	for _, session := range view.Sessions {
		fmt.Fprintf(b, "\n%s (#%s)\n", session.Name, session.ID)
		if session.RecordReadError {
			b.WriteString("  " + clean(session.RecordFallbackNote()) + "\n")
		}
		fmt.Fprintf(b, "  %s\n", teamSessionFacts(session))
		for _, detail := range session.QuestionErrors {
			fmt.Fprintf(b, "  Questions: %s.\n", detail)
		}
		for _, detail := range session.ThreadErrors {
			fmt.Fprintf(b, "  Some messages were not read: %s.\n", detail)
		}
		for _, detail := range session.PresenceErrors {
			fmt.Fprintf(b, "  On and off are unknown: %s.\n", detail)
		}
		b.WriteString("  Mission: not in the team record\n")
		if session.Mission != nil {
			fmt.Fprintf(b, "  %s %s\n", session.Conversation.MissionLabel(), session.Mission.Message.When())
			fmt.Fprintf(b, "  %s\n", session.Mission.Text)
		} else {
			b.WriteString("  The lead has sent the team lead no message yet.\n")
		}
		if report := session.Conversation.LastReport; report != nil {
			fmt.Fprintf(b, "  Last report: %s (%s, %s)\n", report.Text, report.Message.From, report.Message.Created)
		} else {
			b.WriteString("  Last report: none yet\n")
		}
		b.WriteString("  Agents\n")
		for _, agent := range session.Agents {
			parts := []string{clean(agent.Handle), teamRoleLine(agent)}
			if line := teamAskLine(agent.Waiting, true); line != "" {
				parts = append(parts, line)
			}
			if agent.State == string(StationUnknown) && agent.Why != "" {
				parts = append(parts, clean(agent.Why))
			}
			parts = append(parts, teamAgentStateWord(agent))
			fmt.Fprintf(b, "    %s\n", strings.Join(parts, " · "))
		}
		if len(session.Conversation.Messages) == 0 {
			b.WriteString("  No messages yet for this team.\n")
		} else {
			fmt.Fprintf(b, "  Conversation: %s from %s, oldest first\n", pluralize(len(session.Conversation.Messages), "message"), pluralize(len(session.Conversation.Threads), "AMQ thread"))
		}
		if session.Conversation.ThreadsCut {
			fmt.Fprintf(b, "  Only the %d threads with the newest messages are shown.\n", len(session.Conversation.Threads))
		}

		if session.Conversation.QuestionsCut {
			b.WriteString("  Only the newest 50 owner questions per member are shown.\n")
		}
		for _, thread := range session.Conversation.Threads {
			if thread.Cut && len(thread.Between) == 2 {
				fmt.Fprintf(b, "  Only the newest %d messages between %s and %s are shown.\n", thread.Read, clean(thread.Between[0]), clean(thread.Between[1]))
			}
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
			if body := cleanTeamMessageText(message.Body); body != "" {
				for _, line := range strings.Split(body, "\n") {
					fmt.Fprintf(b, "      %s\n", line)
				}
			}
			if message.BodyReadError {
				b.WriteString("      Message body unavailable; metadata remains.\n")
			}
			if message.BodyCut {
				b.WriteString("      The message is longer. This shows its first 4 KB.\n")
			}
		}
	}
}

func cleanTeamMessageText(text string) string {
	text = picture.RedactBody(text)
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = clean(line)
	}
	return strings.Join(lines, "\n")
}

func teamCoderCount(agents []teamAgentFace) int {
	count := 0
	for _, agent := range agents {
		if teamCoder(agent.Role) {
			count++
		}
	}
	return count
}
