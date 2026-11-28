package board

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/presence"
)

// modelPresenceNote is the seat's note for the Floor plate. Only a note
// whose own set time is known and inside the freshness window is current;
// anything else leaves the plate and the side sheet keeps it under Older
// notes (newStation routes it through olderNote).
func modelPresenceNote(a RosterAgent, now time.Time, cfg Config) string {
	note, ageSince, hasAge := presence.NoteDisplay(a.Note, a.NoteAt, now, FreshnessWindow(cfg))
	if note == "" || !hasAge {
		return ""
	}
	return note + " (" + age(ageSince) + " ago)"
}

// olderNote is a Status or Says older than the freshness window, kept for
// the side sheet's Older notes with the age it carries. A record with no
// time for its text reads "set at an unknown time"; nothing is shown when
// the text is absent.
func olderNote(text, at string, now time.Time, window time.Duration) string {
	if text == "" {
		return ""
	}
	if at == "" {
		return text + " (set at an unknown time)"
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return text + " (set at an unknown time)"
	}
	since := now.Sub(t)
	if since <= window {
		return ""
	}
	return text + " (" + age(since) + " ago)"
}
