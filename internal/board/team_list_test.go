package board

import (
	"strings"
	"testing"
	"time"
)

func TestTeamListUsesExistingStationFactsAndServerRows(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	org := &TeamOrgPage{
		Root: &TeamOrgNode{Session: "base", Handle: "coordinator", State: string(StationQuiet), StateWord: "idle"},
		Teams: []TeamOrgTeam{{
			Session: "alpha", Name: "alpha",
			Leads:  []TeamOrgNode{{Session: "alpha", Handle: "lead", Model: "m1", State: string(StationWorking), StateWord: "running"}},
			Coders: []TeamOrgNode{{Session: "alpha", Handle: "coder", Model: "m2", State: string(StationStalled), StateWord: "stalled", WaitingCount: 1}},
		}},
	}
	m := Model{GeneratedAt: now, Config: DefaultConfig(), TeamPage: TeamViewPage{
		Org:      org,
		Sessions: []TeamSessionPage{{Session: "alpha", ID: "team/alpha", Name: "alpha"}},
	}, Stations: []Station{
		{Session: "base", Handle: "coordinator", State: StationQuiet, Harness: "pi", LastActivity: now.Add(-5 * time.Minute)},
		{Session: "alpha", Handle: "lead", State: StationWorking, Harness: "claude", Now: []string{"Ship the List"}, LastActivity: now.Add(-time.Minute)},
		{Session: "alpha", Handle: "coder", State: StationStalled, Harness: "codex", StateWhy: "mail waits"},
	}}
	rows, filters := buildTeamListRows(m, org)
	if len(rows) != 3 {
		t.Fatalf("List rows = %d, want coordinator, lead, and coder", len(rows))
	}
	lead := rows[1]
	if lead.Doing != "Ship the List" || lead.LastActivity != "1 min ago" || lead.Groups != "working" || lead.Harness != "claude" {
		t.Fatalf("lead List facts = %+v", lead)
	}
	coder := rows[2]
	if coder.Groups != "look you" || coder.LastActivity != "not recorded" {
		t.Fatalf("coder List groups = %+v", coder)
	}
	counts := map[string]int{}
	for _, filter := range filters {
		counts[filter.Kind] = filter.Count
	}
	for kind, want := range map[string]int{"all": 3, "look": 1, "you": 1, "working": 1, "idle": 1} {
		if counts[kind] != want {
			t.Errorf("%s filter = %d, want %d", kind, counts[kind], want)
		}
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for _, want := range []string{
		`<div class="team-list" data-team-list hidden>`,
		`data-team-list-filter="look"`, `data-team-list-filter="you"`,
		`data-team-list-groups="look you"`, `data-team-list-open`,
		`Ship the List`, `data-label="Last activity"`, `data-team-detail-body`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Teams List lacks %q", want)
		}
	}
}
