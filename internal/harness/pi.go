package harness

import (
	"regexp"
	"time"
)

// PiSessionReport is the session and process identified in one Pi bridge heartbeat.
type PiSessionReport struct {
	PID       int
	SessionID string
	At        time.Time
}

var piSessionID = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,126}[A-Za-z0-9])?$`)

// ValidPiSessionID implements the bridge revision 4 session_id grammar.
func ValidPiSessionID(id string) bool { return piSessionID.MatchString(id) }
