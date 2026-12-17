package launch

import (
	"fmt"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	seatTitleMaxBytes      = 240
	seatTitleLabelMaxBytes = 120
)

// SeatTitle returns the static terminal label for a seat. Role affects only
// this display label; launch identity and trust still use the handle.
func SeatTitle(session, role, handle string) (string, error) {
	if err := fsq.ValidateHandle(session); err != nil {
		return "", fmt.Errorf("invalid seat title session: %w", err)
	}
	if err := fsq.ValidateHandle(handle); err != nil {
		return "", fmt.Errorf("invalid seat title handle: %w", err)
	}
	if role != "" {
		if err := fsq.ValidateHandle(role); err != nil {
			return "", fmt.Errorf("invalid seat title role: %w", err)
		}
		handle = role + "-" + handle
	}
	handle = boundedTitlePart(handle)
	sessionBytes := seatTitleMaxBytes - len(handle) - 1
	if len(session) > sessionBytes {
		session = session[:sessionBytes]
	}
	return session + "/" + handle, nil
}

func validSeatTitle(title string) bool {
	if len(title) == 0 || len(title) > seatTitleMaxBytes || strings.Count(title, "/") != 1 {
		return false
	}
	session, label, _ := strings.Cut(title, "/")
	return fsq.ValidateHandle(session) == nil && fsq.ValidateHandle(label) == nil
}

func boundedTitlePart(part string) string {
	if len(part) > seatTitleLabelMaxBytes {
		return part[:seatTitleLabelMaxBytes]
	}
	return part
}

func safeSessionTitle(session, fallback string) string {
	if len(session) > 0 && len(session) <= seatTitleMaxBytes && fsq.ValidateHandle(session) == nil {
		return session
	}
	return fallback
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
	fallback := boundedTitlePart(agent.Handle)
	if multiSeat {
		return safeSessionTitle(req.Session, fallback)
	}
	if title := req.Titles[agent.Handle]; validSeatTitle(title) {
		return title
	}
	return fallback
}
