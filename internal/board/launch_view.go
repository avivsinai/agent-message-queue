package board

import "strings"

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
	Session    string
	Generation string
	LeadHandle string
	Reason     string
	Enabled    bool
}

type sessionLaunchView struct {
	LaunchState  string
	CloseOutcome string
	LeadHandle   string
	CloseAction  *pageSessionAction
	ResumeAction *pageSessionAction
}

func addLaunchSessions(f *pageFloor, m Model) {
	publishedLeads := publishedLeadHandles(m)
	bySession := map[string]int{}
	for i := range f.Sessions {
		bySession[f.Sessions[i].Session] = i
		f.Sessions[i].LeadHandle = publishedLeads[f.Sessions[i].Session]
	}
	for _, launch := range m.LaunchSessions {
		i, present := bySession[launch.Name]
		if !present {
			f.Sessions = append(f.Sessions, pageFloorSession{Name: clean(sessionLabel(launch.Name)), Session: launch.Name, Anchor: floorSessionAnchor(launch.Name), Count: "0 seats"})
			i = len(f.Sessions) - 1
			bySession[launch.Name] = i
		}
		applyLaunchState(&f.Sessions[i].sessionLaunchView, launch, m.Conversations)
	}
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
		page.LaunchState = "The team is still running"
		page.CloseAction = &pageSessionAction{Session: launch.Name, LeadHandle: page.LeadHandle, Reason: "Exit every seat first. Ask requires exactly one published lead."}
	default:
		reason := "close preview is unavailable"
		if launch.Close.Reason != "" {
			reason = strings.ReplaceAll(launch.Close.Reason, "_", " ")
		}
		page.LaunchState = "Close state unknown: " + clean(reason)
		page.CloseAction = &pageSessionAction{Session: launch.Name, Reason: "Launch state is unknown; no close action."}
	}
}

// attachTeamLaunchState puts the existing launch preview on the team's own page.
// The boolean lets a closed team remain visible only when its managed launch can resume.
func attachTeamLaunchState(page *TeamSessionPage, model Model) bool {
	page.LeadHandle = PublishedLeadHandle(model, page.Session)
	for _, launch := range model.LaunchSessions {
		if launch.Name == page.Session {
			applyLaunchState(&page.sessionLaunchView, launch, model.Conversations)
			return page.ResumeAction != nil
		}
	}
	return false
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
