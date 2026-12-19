package board

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/execidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func coopExecTestEntry(t *testing.T, base, session, handle string) execidentity.Entry {
	t.Helper()
	root := filepath.Join(base, session)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	baseID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	return execidentity.Entry{Current: true, Record: execidentity.Record{
		Schema: 1, Harness: launch.CodexProvider,
		Holder: launch.HolderIdentity{PID: 4242, ProcessStart: "start", BootID: "boot"}, StartUnix: 1,
		Root: root, BaseRoot: base, Session: session, Me: handle, RootID: rootID, BaseRootID: baseID,
	}}
}

func stubCoopExecAdmission(t *testing.T, entries []execidentity.Entry, state *launch.LeaseState) {
	t.Helper()
	oldList, oldInspect := listCurrentExecRecords, inspectTeamExecHolder
	listCurrentExecRecords = func() ([]execidentity.Entry, error) {
		return append([]execidentity.Entry(nil), entries...), nil
	}
	inspectTeamExecHolder = func(launch.HolderIdentity) (launch.LeaseState, string) {
		return *state, "fake process state"
	}
	t.Cleanup(func() {
		listCurrentExecRecords, inspectTeamExecHolder = oldList, oldInspect
	})
}

func TestCoopExecTeamIncludesRosterSeatsWithoutRecords(t *testing.T) {
	base := t.TempDir()
	entry := coopExecTestEntry(t, base, "plain", "codex")
	state := launch.LeaseValid
	stubCoopExecAdmission(t, []execidentity.Entry{entry}, &state)
	model := Model{GeneratedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Roster: []RosterSession{
		{Session: "plain", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}},
			{RosterEntry: RosterEntry{Session: "plain", Handle: "pi", Harness: "pi"}},
			{RosterEntry: RosterEntry{Session: "plain", Handle: "unrecorded", Harness: "codex"}},
		}},
		{Session: "pi-only", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "pi-only", Handle: "pi", Harness: "pi"}}}},
	}}
	(Snapshot{BaseRoot: base}).fillTeam(&model)
	if len(model.TeamPage.Sessions) != 1 || model.TeamPage.Sessions[0].Session != "plain" {
		t.Fatalf("coop teams = %+v", model.TeamPage.Sessions)
	}
	agents := model.TeamPage.Sessions[0].Agents
	if len(agents) != 3 {
		t.Fatalf("admitted team dropped roster seats: %+v", agents)
	}
	states := make(map[string]teamAgentFace, len(agents))
	for _, agent := range agents {
		states[agent.Handle] = agent
	}
	for _, handle := range []string{"pi", "unrecorded"} {
		if agent, ok := states[handle]; !ok || agent.State != string(StationNotMeasured) || agent.StateWord != "not measured" {
			t.Fatalf("seat without record %q = %+v", handle, agent)
		}
	}
	org := buildTeamOrg(model)
	if org == nil || len(org.Teams) != 1 || len(org.Teams[0].Others) != 3 || org.Teams[0].LeadNote != "no lead recorded" {
		t.Fatalf("coop chart = %+v", org)
	}
	if _, err := os.Stat(filepath.Join(base, "extensions", "amq-team", "teams")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reader created a team record: %v", err)
	}
}

func TestCoopExecAdmissionRejectsWrongRootIdentity(t *testing.T) {
	base := t.TempDir()
	entry := coopExecTestEntry(t, base, "plain", "codex")
	entry.Record.RootID = "v1:other:1:2"
	state := launch.LeaseValid
	stubCoopExecAdmission(t, []execidentity.Entry{entry}, &state)
	roster := []RosterSession{{Session: "plain", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}}}}}
	sessions, seats := coopExecAdmission(base, roster)
	if len(sessions) != 0 || len(seats) != 0 {
		t.Fatalf("wrong root identity admitted a team: %+v, %+v", sessions, seats)
	}
}

func TestCoopExecProcessExitInvalidatesLiveTeam(t *testing.T) {
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	build := l.Build
	base := t.TempDir()
	entry := coopExecTestEntry(t, base, "plain", "codex")
	state := launch.LeaseValid
	stubCoopExecAdmission(t, []execidentity.Entry{entry}, &state)
	roster := []RosterSession{{Session: "plain", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}}}}}
	l.Build = func(ctx context.Context, cfg FileConfig, force bool) Model {
		model := build(ctx, cfg, force)
		model.BaseRoot = base
		model.Roster = roster
		(Snapshot{BaseRoot: base}).fillTeam(&model)
		return model
	}
	l.ReadRequests()
	l.ReadyBytes = func(context.Context, Config, uint64, int64) bool { return true }
	l.Refresh(context.Background(), true)
	if len(l.model.TeamPage.Sessions) != 1 || !l.teamRecordsReady() {
		t.Fatalf("live coop team was not admitted and cache-ready: %+v", l.model.TeamPage.Sessions)
	}
	start := builds
	state = launch.LeaseStale
	if l.teamRecordsReady() {
		t.Fatal("dead coop process left the cached team current")
	}
	l.Refresh(context.Background(), false)
	if builds != start+1 || len(l.model.TeamPage.Sessions) != 0 || !l.teamRecordsReady() {
		t.Fatalf("process exit builds = %d, teams = %+v", builds-start, l.model.TeamPage.Sessions)
	}
}
