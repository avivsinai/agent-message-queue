package board

import (
	"strings"
	"testing"
	"time"
)

func TestTeamListUsesMeasuredStateAndIncludesNonTeamSeats(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Roster: []RosterSession{
		{Session: "base", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "base", Handle: "coordinator", Role: "coordinator", ValidHandle: true}}}},
		{Session: "alpha", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "lead", Role: "lead", ValidHandle: true}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder", Role: "coder", ValidHandle: true}},
		}},
		{Session: "", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "", Handle: "base-coder", Role: "coder", Model: "base-model", ValidHandle: true}}}},
	}, Stations: []Station{
		{Session: "base", Handle: "coordinator", State: StationQuiet},
		{Session: "alpha", Handle: "lead", State: StationQuiet},
		{Session: "alpha", Handle: "coder", State: StationStalled},
		{Session: "", Handle: "base-coder", State: StationWorking},
	}}
	m.Asks = []Ask{{Key: "q", Kind: "question", Human: true, From: Participant{Session: "alpha", Handle: "coder"}, Opened: now}}
	m.Inbox.Items = []OwnerItem{{ID: "q", Kind: "question"}}
	snapshot := Snapshot{BaseRoot: root, Messages: map[string]Message{"q": {Key: "q", ID: "q", Session: "alpha", From: "coder", Kind: "question"}}}
	snapshot.fillTeam(&m)
	if m.TeamPage.Org == nil || len(m.TeamPage.Org.Teams) != 1 || m.TeamPage.Org.Teams[0].Coders[0].State != "waits" {
		t.Fatalf("real TeamOrg waiting projection = %+v", m.TeamPage.Org)
	}
	rows, filters := buildTeamListRows(m, m.TeamPage.Org)
	byHandle := map[string]TeamListRow{}
	for _, row := range rows {
		byHandle[row.Handle] = row
	}
	// Review finding: owner waits do not erase the measured stalled state.
	if got := byHandle["coder"].Groups; got != "look you" {
		t.Fatalf("stalled waiting coder groups = %q", got)
	}
	// Review finding: non-team stations appear in All and state filters with a real panel.
	base := byHandle["base-coder"]
	if base.Team != "Not on a team" || base.Groups != "working" || !base.StandalonePanel || base.PanelID == "" {
		t.Fatalf("non-team List row = %+v", base)
	}
	if len(rows) != 4 {
		t.Fatalf("List rows = %d, want coordinator, lead, coder, and base seat", len(rows))
	}
	counts := map[string]int{}
	for _, filter := range filters {
		counts[filter.Kind] = filter.Count
	}
	if counts["all"] != 4 || counts["look"] != 1 || counts["you"] != 1 || counts["working"] != 1 {
		t.Fatalf("List filter counts = %v", counts)
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for _, want := range []string{`data-team-panel-id="` + base.PanelID + `"`, `id="` + base.PanelID + `" data-team-list-panel`, "Not on a team"} {
		if !strings.Contains(html, want) {
			t.Errorf("Teams List lacks %q", want)
		}
	}
	// Review finding: PR #2767 review found that joined session/handle text could repeat a Team List DOM id.
	collisionRows, _ := buildTeamListRows(Model{Stations: []Station{
		{Session: "a-b", Handle: "c", State: StationWorking},
		{Session: "a", Handle: "b-c", State: StationWorking},
	}}, &TeamOrgPage{})
	if len(collisionRows) != 2 || collisionRows[0].ID == collisionRows[1].ID {
		t.Fatalf("ambiguous session/handle pairs share a DOM id: %+v", collisionRows)
	}
}
