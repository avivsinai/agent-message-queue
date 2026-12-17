package launch

import (
	"fmt"
	"strings"
	"unicode"
)

// SeatTitle returns the static terminal label for a seat. Role affects only
// this display label; launch identity and trust still use the handle.
func SeatTitle(session, role, handle string) (string, error) {
	for _, part := range []string{session, role, handle} {
		if strings.IndexFunc(part, unicode.IsControl) >= 0 {
			return "", fmt.Errorf("seat title contains a control character")
		}
	}
	if session == "" || handle == "" {
		return "", fmt.Errorf("seat title needs a session and handle")
	}
	if role != "" {
		handle = role + "-" + handle
	}
	return session + "/" + handle, nil
}

func titleForPlanned(session string, seat plannedAgent) (string, error) {
	role := ""
	if seat.launch != nil {
		role = seat.launch.Role
	}
	return SeatTitle(session, role, seat.plan.Handle)
}

func titlesForPlanned(session string, seats []plannedAgent) (map[string]string, error) {
	titles := make(map[string]string, len(seats))
	for _, seat := range seats {
		title, err := titleForPlanned(session, seat)
		if err != nil {
			return nil, err
		}
		titles[seat.plan.Handle] = title
	}
	return titles, nil
}

// tmuxWindowTitle preserves the handle-only fallback for direct backend users.
// A layout window with several seats gets the shared session label instead.
func tmuxWindowTitle(req CreateRequest, agent AgentPlan, multiSeat bool) string {
	if multiSeat {
		return req.Session
	}
	if title := req.Titles[agent.Handle]; title != "" {
		return title
	}
	return agent.Handle
}
