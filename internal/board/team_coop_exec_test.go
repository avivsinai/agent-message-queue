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
	listCurrentExecRecords = func([]execidentity.CurrentRoot) ([]execidentity.Entry, error) {
		return append([]execidentity.Entry(nil), entries...), nil
	}
	inspectTeamExecHolder = func(launch.HolderIdentity) (launch.LeaseState, string) {
		return *state, "fake process state"
	}
	t.Cleanup(func() {
		listCurrentExecRecords, inspectTeamExecHolder = oldList, oldInspect
	})
}

func stubCoopExecAdmissionStates(t *testing.T, entries []execidentity.Entry, states map[int]launch.LeaseState) {
	t.Helper()
	oldList, oldInspect := listCurrentExecRecords, inspectTeamExecHolder
	listCurrentExecRecords = func([]execidentity.CurrentRoot) ([]execidentity.Entry, error) {
		return append([]execidentity.Entry(nil), entries...), nil
	}
	inspectTeamExecHolder = func(holder launch.HolderIdentity) (launch.LeaseState, string) {
		if state, ok := states[holder.PID]; ok {
			return state, "fake process state"
		}
		return states[0], "fake process state"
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

func TestCoopExecTeamReadsSymlinkedRootMarker(t *testing.T) {
	// Review finding: absolute and canonical spellings of one root must find the same current record.
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := t.TempDir()
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(base, linked); err != nil {
		t.Fatal(err)
	}
	sessionRoot := filepath.Join(linked, "plain")
	if err := fsq.EnsureRootDirs(sessionRoot); err != nil {
		t.Fatal(err)
	}
	baseID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	record := execidentity.Record{
		Schema: 1, Harness: launch.CodexProvider,
		Holder: launch.HolderIdentity{PID: 4242, ProcessStart: "start", BootID: "boot"}, StartUnix: 1,
		Root: sessionRoot, BaseRoot: linked, Session: "plain", Me: "codex", RootID: rootID, BaseRootID: baseID,
	}
	if err := execidentity.Publish(record); err != nil {
		t.Fatal(err)
	}
	oldList, oldInspect := listCurrentExecRecords, inspectTeamExecHolder
	listCurrentExecRecords = execidentity.ListCurrentFor
	inspectTeamExecHolder = func(launch.HolderIdentity) (launch.LeaseState, string) {
		return launch.LeaseValid, "fake process state"
	}
	t.Cleanup(func() {
		listCurrentExecRecords, inspectTeamExecHolder = oldList, oldInspect
	})
	store, err := NewStore(linked, baseID, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	model := Model{GeneratedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Roster: []RosterSession{
		{Session: "plain", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}}}},
	}}
	snapshot.fillTeam(&model)
	if len(model.TeamPage.Sessions) != 1 || model.TeamPage.Sessions[0].Session != "plain" {
		t.Fatalf("symlinked coop team = %+v", model.TeamPage.Sessions)
	}
}

func TestCoopExecAdmissionRejectsWrongRootIdentity(t *testing.T) {
	base := t.TempDir()
	entry := coopExecTestEntry(t, base, "plain", "codex")
	entry.Record.RootID = "v1:other:1:2"
	state := launch.LeaseValid
	stubCoopExecAdmission(t, []execidentity.Entry{entry}, &state)
	roster := []RosterSession{{Session: "plain", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}}}}}
	sessions, seats := coopExecAdmission(base, "", roster)
	if len(sessions) != 0 || len(seats) != 0 {
		t.Fatalf("wrong root identity admitted a team: %+v, %+v", sessions, seats)
	}
}

func TestCoopExecNoRecordSeatKeepsPresenceState(t *testing.T) {
	// Review finding: presence remains display evidence without admitting a session.
	base := t.TempDir()
	entry := coopExecTestEntry(t, base, "plain", "codex")
	state := launch.LeaseValid
	stubCoopExecAdmission(t, []execidentity.Entry{entry}, &state)
	model := Model{GeneratedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Roster: []RosterSession{
		{Session: "plain", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}},
			{RosterEntry: RosterEntry{Session: "plain", Handle: "pi", Harness: "pi"}},
		}},
	}, Stations: []Station{{Session: "plain", Handle: "pi", State: StationWorking, StateWhy: "presence reports working"}}}
	(Snapshot{BaseRoot: base}).fillTeam(&model)
	if len(model.TeamPage.Sessions) != 1 || len(model.TeamPage.Sessions[0].Agents) != 2 {
		t.Fatalf("coop team with presence = %+v", model.TeamPage.Sessions)
	}
	for _, agent := range model.TeamPage.Sessions[0].Agents {
		if agent.Handle == "pi" && (agent.State != string(StationWorking) || agent.Why != "presence reports working") {
			t.Fatalf("no-record seat with presence = %+v", agent)
		}
	}
}

func TestDeclaredLaunchedTeamKeepsOffSeatState(t *testing.T) {
	// Review finding: a live managed seat's exec record must not relabel dead declared seats.
	for _, evidence := range []string{"declared-only", "ticket-only", "unreadable-ticket"} {
		t.Run(evidence, func(t *testing.T) {
			base := t.TempDir()
			roster := []RosterSession{{Session: "managed", Agents: []RosterAgent{
				{RosterEntry: RosterEntry{Session: "managed", Handle: "managed-lead", Role: "lead", Harness: "codex"}},
				{RosterEntry: RosterEntry{Session: "managed", Handle: "managed-1", Role: "coder", Harness: "codex"}},
			}}}
			switch evidence {
			case "declared-only":
				writeTeamRecordAt(t, base, "managed", "", "2026-12-01T09:00:00Z")
			case "ticket-only", "unreadable-ticket":
				writeLaunchedTeamTicketsForModel(t, base, Model{Roster: roster})
			}
			if evidence == "unreadable-ticket" {
				if err := os.Chmod(launch.ExecutionTicketPath(filepath.Join(base, "managed"), "managed-lead"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			entry := coopExecTestEntry(t, base, "managed", "managed-lead")
			state := launch.LeaseValid
			stubCoopExecAdmission(t, []execidentity.Entry{entry}, &state)
			model := Model{GeneratedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Roster: roster}
			(Snapshot{BaseRoot: base}).fillTeam(&model)
			if len(model.TeamPage.Sessions) != 1 || len(model.TeamPage.Sessions[0].Agents) != 2 {
				t.Fatalf("managed teams = %+v", model.TeamPage.Sessions)
			}
			for _, agent := range model.TeamPage.Sessions[0].Agents {
				if agent.Handle == "managed-1" && (agent.State != string(StationOff) || agent.Why != "no recent seat evidence") {
					t.Fatalf("dead declared seat = %+v", agent)
				}
			}
		})
	}
}

func TestCoopExecSeatExitRefreshesLiveSeatSet(t *testing.T) {
	// Review finding: one seat's process exit must refresh its label while its team stays admitted.
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	build := l.Build
	base := t.TempDir()
	first := coopExecTestEntry(t, base, "plain", "codex")
	second := coopExecTestEntry(t, base, "plain", "agy")
	second.Record.Holder.PID = 4243
	second.Record.Holder.ProcessStart = "second"
	states := map[int]launch.LeaseState{4242: launch.LeaseValid, 4243: launch.LeaseValid}
	stubCoopExecAdmissionStates(t, []execidentity.Entry{first, second}, states)
	roster := []RosterSession{{Session: "plain", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}},
		{RosterEntry: RosterEntry{Session: "plain", Handle: "agy", Harness: "agy"}},
	}}}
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
	if len(l.model.TeamPage.Sessions) != 1 || len(l.model.TeamPage.Sessions[0].Agents) != 2 || !l.teamRecordsReady() {
		t.Fatalf("two live coop seats were not admitted: %+v", l.model.TeamPage.Sessions)
	}
	start := builds
	states[4243] = launch.LeaseStale
	if l.teamRecordsReady() {
		t.Fatal("one dead coop seat left the cached seat set current")
	}
	l.Refresh(context.Background(), false)
	if builds != start+1 || len(l.model.TeamPage.Sessions) != 1 || !l.teamRecordsReady() {
		t.Fatalf("seat exit builds = %d, teams = %+v", builds-start, l.model.TeamPage.Sessions)
	}
	for _, agent := range l.model.TeamPage.Sessions[0].Agents {
		if agent.Handle == "agy" && agent.State != string(StationNotMeasured) {
			t.Fatalf("dead seat after refresh = %+v", agent)
		}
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
