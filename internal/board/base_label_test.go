package board

import (
	"strings"
	"testing"
	"time"
)

// The mixed fixture: a project with named sessions often holds mailboxes
// directly under the base root. The Floor must label that group "base
// root": an empty label would push every base seat into an unnamed
// section above the named sessions and make the preamble unreadable.
func TestFloorLabelsTheBaseRootGroup(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	m := Model{Config: cfg, GeneratedAt: now}
	base := RosterAgent{RosterEntry: RosterEntry{Session: "", Handle: "oldseat", ValidHandle: true, Counted: true, UnreadCount: 2, PresenceStatus: "unknown"}}
	named := RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", PresenceStatus: "active", PresenceAgeSeconds: 30}}
	for _, a := range []RosterAgent{base, named} {
		m.Stations = append(m.Stations, newStation(&m, a, false, now, cfg, now))
	}

	var text strings.Builder
	writeFloor(&text, m, now, false)
	if !strings.Contains(text.String(), "base root") {
		t.Errorf("text floor names the base-root group: missing 'base root' in output:\n%s", text.String())
	}

	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `id="floor-base root"`) {
		t.Errorf("page floor renders base root as the unnamed session's heading")
	}
}
