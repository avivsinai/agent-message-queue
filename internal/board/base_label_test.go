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
func TestBaseRootLabelsInMachineTextAndInbox(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	m := Model{Config: cfg, GeneratedAt: now}
	base := RosterAgent{RosterEntry: RosterEntry{Session: "", Handle: "oldseat", ValidHandle: true, Counted: true, UnreadCount: 2, EligibleCount: 2, OldestUnreadAgeSeconds: 3600, OldestEligibleUnreadAgeSeconds: 3600, PresenceStatus: "unknown"}}
	named := RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", PresenceStatus: "active", PresenceAgeSeconds: 30}}
	for _, a := range []RosterAgent{base, named} {
		m.Stations = append(m.Stations, newStation(&m, a, false, now, cfg, now))
	}
	// Crew roster, the Waiting bay's mail for the owner, and the Inbox mail
	// list: every session label the page or the text view renders must read
	// "base root" for an empty session, never an empty heading or a blank
	// line.
	m.Roster = []RosterSession{{Session: "", Agents: []RosterAgent{base}}, {Session: "s1", Agents: []RosterAgent{named}}}
	m.Gates = []Gate{{Session: "", OpenCount: 1, OldestAgeSeconds: 30}}
	m.Columns = []ColumnView{{ID: ColumnWaiting, Title: "Waiting on you"}}
	m.Inbox.Mail = []OwnerMail{
		{Session: "", Unread: 1, OldestAgeSeconds: 30},
		{Session: "", Unread: 4, OldestAgeSeconds: (15 * 24 * time.Hour).Seconds()},
	}
	foldOldMail(&m.Inbox, cfg)

	var text strings.Builder
	writeFloor(&text, m, now, false)
	if !strings.Contains(text.String(), "base root") {
		t.Errorf("text floor names the base-root group: missing 'base root' in output:\n%s", text.String())
	}
	var inboxText strings.Builder
	writeInbox(&inboxText, m.Inbox, now, false)
	if strings.Contains(inboxText.String(), "  mail:  ") {
		t.Errorf("text inbox must not print a blank session label:\n%s", inboxText.String())
	}
	if !strings.Contains(inboxText.String(), "base root") {
		t.Errorf("text inbox names the base-root session: missing 'base root' in output:\n%s", inboxText.String())
	}

	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	// The owner removed the Inbox Mail tab: the base-root mail counts stay in
	// the text face above and get no Inbox row. Teams names a seat's own
	// unread mail; that is not the owner's mail.
	inbox := viewHTML(t, withoutEmbeddedAssets(page.String()), `<section class="view view-inbox"`)
	if strings.Contains(inbox, "unread message") || strings.Contains(inbox, "older unread") || strings.Contains(inbox, `data-inbox-panel="mail"`) {
		t.Errorf("page inbox still has a mail row")
	}
}
