package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
)

func TestDebugPageInbox(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	open := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "stuck", ValidHandle: true, Counted: true, Harness: harness.Claude,
		Dialog: &RosterDialog{State: "open", OpenedAt: now.Add(-10 * time.Minute).Format(time.RFC3339), Harness: harness.Claude, What: "Bash"},
	}}
	unconfirmed := RosterAgent{RosterEntry: RosterEntry{
		Session: "s2", Handle: "dim", ValidHandle: true, Counted: true,
		Dialog: &RosterDialog{State: "unconfirmed", OpenedAt: now.Add(-4 * time.Hour).Format(time.RFC3339), Harness: harness.Pi, What: "ui_prompt"},
	}}
	m := Model{GeneratedAt: now, Roster: []RosterSession{
		{Session: "s1", Agents: []RosterAgent{open}},
		{Session: "s2", Agents: []RosterAgent{unconfirmed}},
	}}
	buildInbox(&m, nil, map[string]string{}, map[string]bool{}, DefaultConfig())
	p := buildPage(m, "")
	var page strings.Builder
	if err := pageTemplate.Execute(&page, p); err != nil {
		t.Fatal(err)
	}
	seg := page.String()
	t.Logf("HEADLINE=%q COUNT=%d", p.Inbox.Headline, p.Inbox.Count)
	if i := strings.Index(seg, `aria-label="Inbox`); i >= 0 {
		t.Logf("NAV=%s", seg[i:i+50])
	} else {
		t.Logf("NAV=none")
	}
	if i := strings.Index(seg, "stuck waits on a prompt"); i >= 0 {
		t.Logf("ROW=%s", seg[i:i+100])
	} else {
		t.Logf("ROW=absent; page len %d", len(seg))
	}
	if i := strings.Index(seg, "Details"); i >= 0 {
		t.Logf("DETAILS=%s", seg[i:i+240])
	}
}
