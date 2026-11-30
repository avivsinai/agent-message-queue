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
	html := page.String()
	if !strings.Contains(html, `id="floor--base"`) || !strings.Contains(html, `aria-labelledby="floor--base"`) {
		t.Errorf("page floor: unnamed base-root group's heading id and section label are floor--base")
	}
	if !strings.Contains(html, `>base root <span class="stage-count">`) {
		t.Errorf("page floor: base-root group heading still renders the human-readable label 'base root'")
	}
	if strings.Contains(html, `id="floor-base root"`) || strings.Contains(html, `id="floor-base"`) {
		t.Errorf("the unnamed group's id must not be a value a valid session name can produce")
	}
	// Inbox mail row + OldMail row.
	if !strings.Contains(html, `"mail/inbox-`) && !strings.Contains(html, `>base root</`) {
		t.Errorf("page inbox: mail for the owners must name the base-root session; got no 'base root' label")
	}
	// Crew (roster) sections.
	if !strings.Contains(html, `<h2>base root</h2>`) {
		t.Errorf("page crew (roster / quiet mailboxes): base-root section's <h2> base root </h2> is missing")
	}
	// Waiting bay gate line.
	if strings.Contains(html, `<li>: `) {
		t.Errorf("page waiting: the operator-gate line must not begin ': unread message' on an empty session label")
	}
	if !strings.Contains(html, `base root: 1 unread message`) {
		t.Errorf("page waiting: operator gate for the base root names it")
	}
	if strings.Contains(html, `<h3 class="title"`) && !strings.Contains(html, `<h3 class="title">base root</h3>`) {
		t.Errorf("page inbox mail heading for the base-root session is blank or renamed")
	}
}
