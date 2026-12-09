package board

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func TestReadTeamPreservesExactSeatFactsAndSessionIsolation(t *testing.T) {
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
	if len(view.Sessions) != 2 || len(view.Sessions[0].Agents) != 3 || len(view.Sessions[1].Agents) != 1 {
		t.Fatalf("groups = %+v", view.Sessions)
	}
	alpha, beta := view.Sessions[0].Agents[1], view.Sessions[1].Agents[0]
	if view.Sessions[0].Agents[0].Handle != "captain" {
		t.Fatalf("declared lead did not come first: %+v", view.Sessions[0].Agents)
	}
	if alpha.State != StationOff || beta.State != StationWorking || alpha.Model != "provider/declared" || beta.Model != "" {
		t.Fatalf("same handle shared state or model across sessions: alpha=%+v beta=%+v", alpha, beta)
	}
	if alpha.Cwd != "~/work/repo" || beta.Cwd != "worktree" {
		t.Fatalf("safe paths: alpha=%q beta=%q", alpha.Cwd, beta.Cwd)
	}
	if alpha.Activity == nil || alpha.Activity.State != "idle" || !alpha.Activity.BackgroundActive || alpha.Activity.SessionID != "alpha-hook" || alpha.Activity.SourceGeneration != "generation-a" {
		t.Fatalf("alpha activity = %+v", alpha.Activity)
	}
	if beta.Activity == nil || beta.Activity.State != "running" || beta.Activity.SessionID != "beta-hook" {
		t.Fatalf("beta activity = %+v", beta.Activity)
	}
	if view.Sessions[0].Agents[0].State != StationUnknown || view.Sessions[0].Agents[0].Activity != nil {
		t.Fatalf("missing station produced activity: %+v", view.Sessions[0].Agents[0])
	}
	if encoded, err := json.Marshal(readTeam(nil, nil, nil)); err != nil || string(encoded) != `{"sessions":[]}` {
		t.Fatalf("empty view = %s, err = %v", encoded, err)
	}
	if view.Sessions[0].Agents[2].State != StationUnknown {
		t.Fatalf("quiet seat is missing its current Floor facts: %+v", view.Sessions[0].Agents[2])
	}
}

func TestTeamCwdOnlyUsesAKnownHomePrefix(t *testing.T) {
	const home = "/known/home"
	for _, test := range []struct{ cwd, want string }{
		{cwd: home, want: "~"},
		{cwd: home + "/workspace/repo", want: "~/workspace/repo"},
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
	alpha := RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: "shared"}}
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
	if view.Sessions[1].Agents[0].Spend != nil {
		t.Fatalf("another session's one-day spend leaked into seven days: %+v", view.Sessions[1].Agents[0].Spend)
	}
	legacyAgent := RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: "shared"}}
	legacyAgent.Usage = []Usage{{Window: "7d", Unpriced: 64}}
	legacy := readTeam([]RosterSession{{Session: "alpha", Agents: []RosterAgent{legacyAgent}}}, nil, nil)
	spend = legacy.Sessions[0].Agents[0].Spend
	if spend == nil || spend.CostUSD != nil || spend.Unpriced != 64 {
		t.Fatalf("legacy unpriced spend was replaced with a zero amount: %+v", spend)
	}
}
