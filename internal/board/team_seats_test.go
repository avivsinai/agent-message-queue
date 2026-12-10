package board

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func TestReadTeamPreservesSafeSeatFactsAndSessionIsolation(t *testing.T) {
	const home = "/known/home"
	roster := []RosterSession{
		{
			Session: "alpha",
			Agents: []RosterAgent{
				{RosterEntry: RosterEntry{Session: "alpha", Handle: "shared", Harness: "pi", Role: "coder", Cwd: home + "/work/repo", Model: "provider/declared"}},
				{RosterEntry: RosterEntry{Session: "alpha", Handle: "captain", Harness: "claude", Role: "lead"}},
				{RosterEntry: RosterEntry{Session: "alpha", Handle: "user", Human: true, Role: "coordinator"}},
			},
			Quiet: []RosterAgent{
				{RosterEntry: RosterEntry{Session: "alpha", Handle: "sleeper", Harness: "pi"}},
			},
		},
		{
			Session: "beta",
			Agents: []RosterAgent{
				{RosterEntry: RosterEntry{Session: "beta", Handle: "shared", Harness: "pi", Role: "coder", Cwd: "/elsewhere/private/worktree"}},
			},
		},
	}
	stations := []Station{
		{Session: "alpha", Handle: "shared", State: StationOff, HookActivity: &presence.HookActivity{State: "idle", ObservedAt: "2026-12-08T19:00:00Z", BackgroundActive: true, SessionID: "alpha-hook", SourceGeneration: "generation-a"}},
		{Session: "beta", Handle: "shared", State: StationWorking, HookActivity: &presence.HookActivity{State: "running", ObservedAt: "2026-12-08T20:00:00Z", SessionID: "beta-hook"}},
	}
	view := readTeamWithHome(roster, stations, nil, home)
	if len(view.Sessions) != 2 || len(view.Sessions[0].Agents) != 2 || len(view.Sessions[1].Agents) != 1 {
		t.Fatalf("groups = %+v", view.Sessions)
	}
	alpha, beta := view.Sessions[0].Agents[1], view.Sessions[1].Agents[0]
	if view.Sessions[0].Agents[0].Handle != "captain" {
		t.Fatalf("declared lead did not come first: %+v", view.Sessions[0].Agents)
	}
	if alpha.State != StationOff || beta.State != StationWorking || alpha.Model != "provider/declared" || beta.Model != "" {
		t.Fatalf("same handle shared state or model across sessions: alpha=%+v beta=%+v", alpha, beta)
	}
	if alpha.Cwd != "repo" || beta.Cwd != "worktree" {
		t.Fatalf("safe paths: alpha=%q beta=%q", alpha.Cwd, beta.Cwd)
	}
	if alpha.Activity == nil || alpha.Activity.State != "idle" || !alpha.Activity.BackgroundActive || alpha.Activity.SessionID != "" || alpha.Activity.SourceGeneration != "" || stations[0].HookActivity.SourceGeneration != "generation-a" {
		t.Fatalf("alpha activity = %+v", alpha.Activity)
	}
	if beta.Activity == nil || beta.Activity.State != "running" || beta.Activity.SessionID != "" {
		t.Fatalf("beta activity = %+v", beta.Activity)
	}
	if view.Sessions[0].Agents[0].State != StationOff || view.Sessions[0].Agents[0].Activity != nil {
		t.Fatalf("missing station produced activity: %+v", view.Sessions[0].Agents[0])
	}
	if encoded, err := json.Marshal(readTeam(nil, nil, nil)); err != nil || string(encoded) != `{"sessions":[],"not_on_team":[]}` {
		t.Fatalf("empty view = %s, err = %v", encoded, err)
	}
}

func TestReadTeamDistinguishesAbsentStationsFromUnknownState(t *testing.T) {
	roster := []RosterSession{
		{Session: "", Agents: []RosterAgent{{RosterEntry: RosterEntry{Handle: "bare"}}}},
		{Session: "alpha", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "lead", Role: "lead"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "builder", Role: "builder"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "reading"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "idle"}},
		}},
		{Session: "beta", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "beta", Handle: "builder", Role: "builder"}}}},
	}
	view := readTeam(roster, []Station{{Session: "alpha", Handle: "reading"}}, nil)
	if len(view.Sessions) != 2 || len(view.Sessions[0].Agents) != 3 || len(view.Sessions[1].Agents) != 1 {
		t.Fatalf("station/role filtering = %+v", view.Sessions)
	}
	for _, seat := range view.NotOnTeam {
		t.Errorf("a missing-station mailbox was paired as recent evidence: %+v", seat)
	}
	alpha := view.Sessions[0].Agents
	byHandle := map[string]TeamSeat{}
	for _, seat := range alpha {
		byHandle[seat.Handle] = seat
	}
	if byHandle["lead"].State != StationOff || byHandle["builder"].State != StationOff {
		t.Fatalf("declared seats without stations are not off: %+v", byHandle)
	}
	if byHandle["reading"].State != StationUnknown {
		t.Fatalf("present station without a reading is not unknown: %+v", byHandle["reading"])
	}
	if _, found := byHandle["idle"]; found {
		t.Fatalf("roleless idle mailbox is presented as a seat: %+v", alpha)
	}
	if view.Sessions[1].Agents[0].State != StationOff {
		t.Fatalf("other-session absence = %+v", view.Sessions[1].Agents[0])
	}
}

func TestReadTeamSeparatesNonTeamsAndUnpairedStations(t *testing.T) {
	roster := []RosterSession{
		{Session: "", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Handle: "coordinator", Role: "coordinator"}},
			{RosterEntry: RosterEntry{Handle: "observer"}},
		}},
		{Session: "building", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "building", Handle: "builder", Role: "builder"}}}},
	}
	stations := []Station{
		{Handle: "observer", State: StationWorking},
		{Session: "building", Handle: "builder", State: StationQuiet},
		{Session: "extra", Handle: "unpaired", State: StationQuiet},
	}
	view := readTeam(roster, stations, nil)
	if len(view.Sessions) != 1 || view.Sessions[0].Session != "building" || len(view.Sessions[0].Agents) != 1 {
		t.Fatalf("coordinator-only root became a team or builder-only team was lost: %+v", view.Sessions)
	}
	if len(view.NotOnTeam) != 2 || view.NotOnTeam[0].Handle != "observer" || view.NotOnTeam[1].Handle != "unpaired" {
		t.Fatalf("not-on-a-team projection = %+v", view.NotOnTeam)
	}
	for _, seat := range view.NotOnTeam {
		if seat.Handle == "coordinator" {
			t.Fatalf("coordinator became an ordinary seat: %+v", view.NotOnTeam)
		}
	}
}

func TestTeamCwdIsOnlyABasenameLabel(t *testing.T) {
	const home = "/known/home"
	for _, test := range []struct{ cwd, want string }{
		{cwd: home, want: "Home"},
		{cwd: home + "/workspace/repo", want: "repo"},
		{cwd: home + "/worktrees/aaaaaaaa-0000-4000-8000-000000000001", want: opaqueContainerRef("cwd", "aaaaaaaa-0000-4000-8000-000000000001").String()},
		{cwd: home + "-sibling/private", want: "private"},
		{cwd: "/outside/private", want: "private"},
		{cwd: "/srv/config", want: "config"},
		{cwd: `C:\foreign\work`, want: "work"},
		{cwd: "", want: ""},
	} {
		if got := teamCwd(test.cwd, home); got != test.want {
			t.Errorf("teamCwd(%q) = %q, want %q", test.cwd, got, test.want)
		}
	}
}

func TestReadTeamAggregatesOnlyTheSevenDayWindow(t *testing.T) {
	firstCost, secondCost, otherWindowCost := 1.50, 2.00, 99.00
	asOf := time.Date(2026, 12, 8, 19, 0, 0, 0, time.UTC)
	oneDayCost := otherWindowCost
	alpha := RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: "shared", Role: "coder"}}
	alpha.Usage = []Usage{{Window: "7d", CostUSD: &oneDayCost}}
	roster := []RosterSession{
		{Session: "alpha", Agents: []RosterAgent{alpha}},
		{Session: "beta", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "beta", Handle: "shared"}}}},
	}
	first := WorkerUsage{Session: "alpha", Handle: "shared", Usage: []Usage{
		{Window: "7d", CostUSD: &firstCost, CostKind: "list price", Unpriced: 70, Partial: true, AsOf: asOf},
	}}
	second := WorkerUsage{Session: "alpha", Handle: "shared", Usage: []Usage{
		{Window: "7d", CostUSD: &secondCost, CostKind: "list price", Unpriced: 30, AsOf: asOf.Add(time.Hour)},
	}}
	other := WorkerUsage{Session: "beta", Handle: "shared", Usage: []Usage{
		{Window: "1d", CostUSD: &otherWindowCost},
	}}
	canonical := &UsageView{Accounts: []AccountUsage{
		{Key: "one", Workers: []WorkerUsage{first}},
		{Key: "two", Workers: []WorkerUsage{second}},
		{Key: "other", Workers: []WorkerUsage{other}},
	}}
	view := readTeam(roster, nil, canonical)
	spend := view.Sessions[0].Agents[0].Spend
	if spend == nil || spend.CostUSD == nil || *spend.CostUSD != 3.50 || spend.Unpriced != 100 || !spend.Partial || spend.Window != "7d" || spend.CostKind != "list price" {
		t.Fatalf("seven-day spend = %+v", spend)
	}
	if !spend.AsOf.Equal(asOf.Add(time.Hour)) {
		t.Fatalf("spend date = %v, want latest source date", spend.AsOf)
	}
	if len(view.NotOnTeam) != 1 || view.NotOnTeam[0].Spend != nil {
		t.Fatalf("another session's one-day spend leaked into seven days: %+v", view.NotOnTeam)
	}
	legacyAgent := RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: "shared"}}
	legacyAgent.Usage = []Usage{{Window: "7d", Unpriced: 64}}
	legacy := readTeam([]RosterSession{{Session: "alpha", Agents: []RosterAgent{legacyAgent}}}, nil, nil)
	spend = legacy.NotOnTeam[0].Spend
	if spend == nil || spend.CostUSD != nil || spend.Unpriced != 64 {
		t.Fatalf("legacy unpriced spend was replaced with a zero amount: %+v", spend)
	}
}
