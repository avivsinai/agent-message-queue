package board

import (
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func publishedLeadHandles(model Model) map[string]string {
	leads := map[string]map[string]struct{}{}
	add := func(session, handle, role string) {
		if session == "" || handle == "" || role != "lead" {
			return
		}
		if leads[session] == nil {
			leads[session] = map[string]struct{}{}
		}
		leads[session][handle] = struct{}{}
	}
	for _, roster := range model.Roster {
		for _, agent := range append(append([]RosterAgent{}, roster.Agents...), roster.Quiet...) {
			add(roster.Session, agent.Handle, agent.Role)
		}
	}
	if len(model.Roster) == 0 {
		for _, station := range model.Stations {
			add(station.Session, station.Handle, station.Role)
		}
	}
	result := map[string]string{}
	for session, handles := range leads {
		if len(handles) == 1 {
			for handle := range handles {
				result[session] = handle
			}
		}
	}
	return result
}

// PublishedLeadHandle names the unique declared lead of a session, or ""
// when the published roster has zero or multiple leads. A quiet or dormant
// lead still has a declaration; liveness does not remove it.
func PublishedLeadHandle(model Model, session string) string {
	return publishedLeadHandles(model)[session]
}

type pageSessionAction struct {
	Session     string
	Generation  string
	LeadHandle  string
	StopWarning string
	Reason      string
	Enabled     bool
}

type sessionLaunchView struct {
	LaunchState  string
	CloseOutcome string
	LeadHandle   string
	CloseAction  *pageSessionAction
	ResumeAction *pageSessionAction
}

func applyLaunchState(page *sessionLaunchView, launch SessionInfo, conversations []Conversation) {
	if launch.Close != nil {
		page.CloseOutcome = launch.Close.Outcome
	}
	if launch.Reboot != nil && launch.Reboot.Status == "eligible" && launch.Reboot.Generation != "" {
		page.ResumeAction = &pageSessionAction{Session: launch.Name, Generation: launch.Reboot.Generation, Enabled: true}
		page.LaunchState = "Ready to reopen after a restart"
		return
	}
	if launch.Close == nil {
		page.LaunchState = "Close state unknown: close preview is unavailable"
		return
	}
	switch launch.Close.Outcome {
	case "would_close":
		page.LaunchState = "Ready to close"
		page.CloseAction = &pageSessionAction{Session: launch.Name, Generation: launch.Close.Generation, Enabled: launch.Close.Generation != ""}
		if page.CloseAction.Generation == "" {
			page.CloseAction.Reason = "The launch generation is unknown."
		}
	case "already_closed", "closed":
		page.LaunchState = "Closed"
		page.ResumeAction = &pageSessionAction{Session: launch.Name, Enabled: launchConversationsReady(launch, conversations)}
		if !page.ResumeAction.Enabled && page.ResumeAction.Generation == "" {
			page.ResumeAction.Reason = "Every seat needs a ready launch conversation before reopening."
		}
	case "action_required":
		// The close outcome is a preview of a close asked now. Every team with
		// a live seat previews action_required, so it is not a close request
		// and the page shows no close status for it. After the owner asks the
		// team lead to close, the page script says it waits for the team.
		page.CloseAction = &pageSessionAction{Session: launch.Name, LeadHandle: page.LeadHandle, Reason: "Exit every seat first. Ask requires exactly one published lead."}
		page.CloseAction.StopWarning = closeStopWarning(launch.Name, conversations)
	default:
		reason := "close preview is unavailable"
		if launch.Close.Reason != "" {
			reason = strings.ReplaceAll(launch.Close.Reason, "_", " ")
		}
		page.LaunchState = "Close state unknown: " + clean(reason)
		page.CloseAction = &pageSessionAction{Session: launch.Name, Reason: "Launch state is unknown; no close action."}
	}
}

func closeStopWarning(session string, conversations []Conversation) string {
	var claudeSeat, codexSeat bool
	for _, c := range conversations {
		if c.Session != session || c.Source != "launch" {
			continue
		}
		claudeSeat = claudeSeat || c.Provider == launch.ClaudeProvider
		codexSeat = codexSeat || c.Provider == launch.CodexProvider
	}
	return launch.CloseStopWarning(claudeSeat, codexSeat)
}

func launchConversationsReady(launch SessionInfo, conversations []Conversation) bool {
	ready := map[string]bool{}
	for _, c := range conversations {
		if c.Session == launch.Name && c.Source == "launch" && c.State == "ready" && c.ID != "" {
			ready[c.Handle] = true
		}
	}
	seats := 0
	for _, handle := range launch.Agents {
		if handle == reservedHuman {
			continue
		}
		seats++
		if !ready[handle] {
			return false
		}
	}
	return seats > 0
}
