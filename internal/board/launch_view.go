package board

import "strings"

type pageSessionAction struct {
	Session    string
	Generation string
	LeadHandle string
	Reason     string
	Enabled    bool
}

func addLaunchSessions(f *pageFloor, m Model) {
	bySession := map[string]int{}
	for i := range f.Sessions {
		bySession[f.Sessions[i].Session] = i
		leadHandle, leads := "", 0
		for _, station := range m.Stations {
			if station.Session == f.Sessions[i].Session && station.Role == "lead" {
				leadHandle = station.Handle
				leads++
			}
		}
		if leads == 1 {
			f.Sessions[i].LeadHandle = leadHandle
		}
	}
	for _, launch := range m.LaunchSessions {
		i, present := bySession[launch.Name]
		if !present {
			f.Sessions = append(f.Sessions, pageFloorSession{Name: clean(sessionLabel(launch.Name)), Session: launch.Name, Anchor: floorSessionAnchor(launch.Name), Count: "0 seats"})
			i = len(f.Sessions) - 1
			bySession[launch.Name] = i
		}
		applyLaunchState(&f.Sessions[i], launch, m.Conversations)
	}
}

func applyLaunchState(page *pageFloorSession, launch SessionInfo, conversations []Conversation) {
	if launch.Close != nil {
		page.CloseOutcome = launch.Close.Outcome
		page.LaunchState = launch.Close.Outcome
		if launch.Close.Reason != "" {
			page.LaunchState += ": " + clean(strings.ReplaceAll(launch.Close.Reason, "_", " "))
		}
	}
	if launch.Reboot != nil && launch.Reboot.Status == "eligible" && launch.Reboot.Generation != "" {
		page.ResumeAction = &pageSessionAction{Session: launch.Name, Generation: launch.Reboot.Generation, Enabled: true}
	}
	if launch.Close == nil {
		page.LaunchState = "Launch state unknown"
		return
	}
	switch launch.Close.Outcome {
	case "would_close":
		page.CloseAction = &pageSessionAction{Session: launch.Name, Generation: launch.Close.Generation, Enabled: launch.Close.Generation != ""}
		if page.CloseAction.Generation == "" {
			page.CloseAction.Reason = "The launch generation is unknown."
		}
	case "already_closed":
		page.ResumeAction = &pageSessionAction{Session: launch.Name, Enabled: launchConversationsReady(launch, conversations)}
		if !page.ResumeAction.Enabled && page.ResumeAction.Generation == "" {
			page.ResumeAction.Reason = "Every seat needs a ready launch conversation before reopening."
		}
		if launch.Reboot != nil && launch.Reboot.Status == "eligible" && launch.Reboot.Generation != "" {
			page.ResumeAction = &pageSessionAction{Session: launch.Name, Generation: launch.Reboot.Generation, Enabled: true}
		}
	case "action_required":
		page.CloseAction = &pageSessionAction{Session: launch.Name, LeadHandle: page.LeadHandle, Reason: "Exit every seat first. Ask requires exactly one published lead."}
	default:
		page.CloseAction = &pageSessionAction{Session: launch.Name, Reason: "Launch state is unknown; no close action."}
	}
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
