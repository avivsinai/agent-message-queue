package board

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func coopExecTestEntry(t *testing.T, base, session, handle string) harnessidentity.ExecEntry {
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
	return harnessidentity.ExecEntry{Current: true, Record: harnessidentity.ExecRecord{
		Schema: 1, Harness: launch.CodexProvider,
		Holder: launch.HolderIdentity{PID: 4242, ProcessStart: "start", BootID: "boot"}, StartUnix: 1,
		Root: root, BaseRoot: base, Session: session, Me: handle, RootID: rootID, BaseRootID: baseID,
	}}
}

func fakeCoopExecAdmission(t *testing.T, entries []harnessidentity.ExecEntry, state *launch.LeaseState) (execRecordReader, execHolderInspector) {
	t.Helper()
	read := func([]harnessidentity.ExecCurrentRoot) ([]harnessidentity.ExecEntry, error) {
		return append([]harnessidentity.ExecEntry(nil), entries...), nil
	}
	inspect := func(launch.HolderIdentity) (launch.LeaseState, string) {
		return *state, "fake process state"
	}
	return read, inspect
}

func TestCoopExecTeamIncludesRosterSeatsWithoutRecords(t *testing.T) {
	base := t.TempDir()
	entry := coopExecTestEntry(t, base, "plain", "codex")
	state := launch.LeaseValid
	read, inspect := fakeCoopExecAdmission(t, []harnessidentity.ExecEntry{entry}, &state)
	model := Model{GeneratedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Roster: []RosterSession{
		{Session: "plain", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}},
			{RosterEntry: RosterEntry{Session: "plain", Handle: "pi", Harness: "pi"}},
			{RosterEntry: RosterEntry{Session: "plain", Handle: "unrecorded", Harness: "codex"}},
		}},
		{Session: "pi-only", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "pi-only", Handle: "pi", Harness: "pi"}}}},
	}}
	(Snapshot{BaseRoot: base}).fillTeamWithAdmissionSources(&model, read, inspect)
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
	record := harnessidentity.ExecRecord{
		Schema: 1, Harness: launch.CodexProvider,
		Holder: launch.HolderIdentity{PID: 4242, ProcessStart: "start", BootID: "boot"}, StartUnix: 1,
		Root: sessionRoot, BaseRoot: linked, Session: "plain", Me: "codex", RootID: rootID, BaseRootID: baseID,
	}
	if err := harnessidentity.ExecPublish(record); err != nil {
		t.Fatal(err)
	}
	inspect := func(launch.HolderIdentity) (launch.LeaseState, string) {
		return launch.LeaseValid, "fake process state"
	}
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
	snapshot.fillTeamWithAdmissionSources(&model, harnessidentity.ExecListCurrentFor, inspect)
	if len(model.TeamPage.Sessions) != 1 || model.TeamPage.Sessions[0].Session != "plain" {
		t.Fatalf("symlinked coop team = %+v", model.TeamPage.Sessions)
	}
}

func TestCoopExecUnreadableRecordSetsExecStoreNotice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := t.TempDir()
	entry := coopExecTestEntry(t, base, "plain", "codex")
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	entry.Record.Holder = holder
	if err := harnessidentity.ExecPublish(entry.Record); err != nil {
		t.Fatal(err)
	}
	records := filepath.Join(home, ".amq", "exec-records", "records")
	names, err := os.ReadDir(records)
	if err != nil || len(names) != 1 {
		t.Fatalf("exec records = %v, err %v", names, err)
	}
	if err := os.WriteFile(filepath.Join(records, names[0].Name()), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	model := Model{GeneratedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Roster: []RosterSession{
		{Session: "plain", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}},
			{RosterEntry: RosterEntry{Session: "plain", Handle: "pi", Harness: "pi"}},
		}},
	}}
	(Snapshot{BaseRoot: base}).fillTeam(&model)
	const notice = "Some coop teams may be missing: the exec store could not be read (record)."
	if got := model.TeamPage.ExecStoreNotice(); got != notice {
		t.Fatalf("unreadable current record notice = %q, want %q", got, notice)
	}
	// The page says the same in plain words, without the store's name or the
	// failure kind.
	var page strings.Builder
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	if html := withoutEmbeddedAssets(page.String()); !strings.Contains(html, `data-team-exec-store-error>Some teams may be missing: the board could not read which agents are running.</p>`) || strings.Contains(html, "exec store") {
		t.Fatal("Teams does not say in plain words that some teams may be missing")
	}
}

func TestTeamRecordsReadyChecksExecStoreNotice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := t.TempDir()
	writeTeamRecordAt(t, base, "managed", "", "2026-12-01T09:00:00Z")
	entry := coopExecTestEntry(t, base, "plain", "codex")
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	entry.Record.Holder = holder
	if err := harnessidentity.ExecPublish(entry.Record); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(home, ".amq", "exec-records")
	names, err := os.ReadDir(filepath.Join(store, "records"))
	if err != nil || len(names) != 1 {
		t.Fatalf("exec records = %v, err %v", names, err)
	}
	if err := os.WriteFile(filepath.Join(store, "records", names[0].Name()), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	model := Model{BaseRoot: base, GeneratedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Roster: []RosterSession{
		{Session: "managed", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "managed", Handle: "managed-lead", Role: "lead", Harness: "codex"}}}},
		{Session: "plain", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}}}},
	}}
	(Snapshot{BaseRoot: base}).fillTeam(&model)
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	l.model = model
	if !l.teamRecordsReady() {
		t.Fatal("initial exec-store notice was not cache-ready")
	}
	if err := os.RemoveAll(store); err != nil {
		t.Fatal(err)
	}
	if l.teamRecordsReady() {
		t.Fatal("cache kept the old exec-store notice after the store became readable")
	}
}

func TestCoopExecAdmissionRejectsWrongRootIdentity(t *testing.T) {
	base := t.TempDir()
	entry := coopExecTestEntry(t, base, "plain", "codex")
	entry.Record.RootID = "v1:other:1:2"
	state := launch.LeaseValid
	read, inspect := fakeCoopExecAdmission(t, []harnessidentity.ExecEntry{entry}, &state)
	roster := []RosterSession{{Session: "plain", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}}}}}
	sessions, seats, unknown := coopExecAdmission(base, "", roster, read, inspect)
	if len(sessions) != 0 || len(seats) != 0 || len(unknown) != 0 {
		t.Fatalf("wrong root identity admitted a team: %+v, %+v", sessions, seats)
	}
}

func TestCoopExecUnverifiedHolderSetsExecStoreNotice(t *testing.T) {
	base := t.TempDir()
	entry := coopExecTestEntry(t, base, "plain", "codex")
	state := launch.LeaseUnverified
	read, inspect := fakeCoopExecAdmission(t, []harnessidentity.ExecEntry{entry}, &state)
	model := Model{GeneratedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Roster: []RosterSession{
		{Session: "plain", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}}}},
	}}
	(Snapshot{BaseRoot: base}).fillTeamWithAdmissionSources(&model, read, inspect)
	const notice = "Some coop teams may be missing: the exec store could not be read (process)."
	if got := model.TeamPage.ExecStoreNotice(); got != notice {
		t.Fatalf("unverified holder notice = %q, want %q", got, notice)
	}
}

func TestCoopExecNoRecordSeatKeepsPresenceState(t *testing.T) {
	base := t.TempDir()
	entry := coopExecTestEntry(t, base, "plain", "codex")
	state := launch.LeaseValid
	read, inspect := fakeCoopExecAdmission(t, []harnessidentity.ExecEntry{entry}, &state)
	model := Model{GeneratedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Roster: []RosterSession{
		{Session: "plain", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}},
			{RosterEntry: RosterEntry{Session: "plain", Handle: "pi", Harness: "pi"}},
		}},
	}, Stations: []Station{{Session: "plain", Handle: "pi", State: StationWorking, StateWhy: "presence reports working"}}}
	(Snapshot{BaseRoot: base}).fillTeamWithAdmissionSources(&model, read, inspect)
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
			read, inspect := fakeCoopExecAdmission(t, []harnessidentity.ExecEntry{entry}, &state)
			model := Model{GeneratedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), Roster: roster}
			(Snapshot{BaseRoot: base}).fillTeamWithAdmissionSources(&model, read, inspect)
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

type coopExecProcess struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  bool
}

func startCoopExecProcess(t *testing.T) *coopExecProcess {
	t.Helper()
	cmd := exec.Command("sh", "-c", "printf 'ready\\n'; read -r line || true")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	process := &coopExecProcess{cmd: cmd, stdin: stdin}
	ready, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || ready != "ready\n" {
		_ = process.cmd.Process.Kill()
		_ = process.cmd.Wait()
		process.done = true
		t.Fatalf("child exec readiness = %q: %v", ready, err)
	}
	t.Cleanup(func() {
		_ = process.stdin.Close()
		if !process.done {
			_ = process.cmd.Process.Kill()
			_ = process.cmd.Wait()
		}
	})
	return process
}

func (p *coopExecProcess) holder(t *testing.T) launch.HolderIdentity {
	t.Helper()
	holder, err := launch.HolderOf(p.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	return holder
}

func (p *coopExecProcess) stop(t *testing.T) {
	t.Helper()
	if err := p.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	p.done = true
}

func publishCoopExecProcess(t *testing.T, base, session, handle string, process *coopExecProcess) {
	t.Helper()
	entry := coopExecTestEntry(t, base, session, handle)
	entry.Record.Holder = process.holder(t)
	if err := harnessidentity.ExecPublish(entry.Record); err != nil {
		t.Fatal(err)
	}
}

func TestCoopExecSeatExitRefreshesLiveSeatSet(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	build := l.Build
	base := t.TempDir()
	first, second := startCoopExecProcess(t), startCoopExecProcess(t)
	publishCoopExecProcess(t, base, "plain", "codex", first)
	publishCoopExecProcess(t, base, "plain", "agy", second)
	roster := []RosterSession{{Session: "plain", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}},
		{RosterEntry: RosterEntry{Session: "plain", Handle: "agy", Harness: "agy"}},
	}}}
	l.Build = func(ctx context.Context, cfg FileConfig) Model {
		model := build(ctx, cfg)
		model.BaseRoot = base
		model.Roster = roster
		(Snapshot{BaseRoot: base}).fillTeam(&model)
		return model
	}
	l.ReadRequests()
	l.ReadyBytes = func(context.Context, Config, uint64, int64) bool { return false }
	l.Refresh(context.Background())
	if len(l.model.TeamPage.Sessions) != 1 || len(l.model.TeamPage.Sessions[0].Agents) != 2 || !l.teamRecordsReady() {
		t.Fatalf("two live coop seats were not admitted: %+v", l.model.TeamPage.Sessions)
	}
	l.ReadyBytes = func(context.Context, Config, uint64, int64) bool { return true }
	start := builds
	second.stop(t)
	if l.teamRecordsReady() {
		t.Fatal("one dead coop seat left the cached seat set current")
	}
	l.Refresh(context.Background())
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
	t.Setenv("HOME", t.TempDir())
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	build := l.Build
	base := t.TempDir()
	process := startCoopExecProcess(t)
	publishCoopExecProcess(t, base, "plain", "codex", process)
	roster := []RosterSession{{Session: "plain", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}}}}}
	l.Build = func(ctx context.Context, cfg FileConfig) Model {
		model := build(ctx, cfg)
		model.BaseRoot = base
		model.Roster = roster
		(Snapshot{BaseRoot: base}).fillTeam(&model)
		return model
	}
	l.ReadRequests()
	l.ReadyBytes = func(context.Context, Config, uint64, int64) bool { return false }
	l.Refresh(context.Background())
	if len(l.model.TeamPage.Sessions) != 1 || !l.teamRecordsReady() {
		t.Fatalf("live coop team was not admitted and cache-ready: %+v", l.model.TeamPage.Sessions)
	}
	l.ReadyBytes = func(context.Context, Config, uint64, int64) bool { return true }
	start := builds
	process.stop(t)
	if l.teamRecordsReady() {
		t.Fatal("dead coop process left the cached team current")
	}
	l.Refresh(context.Background())
	if builds != start+1 || len(l.model.TeamPage.Sessions) != 0 || !l.teamRecordsReady() {
		t.Fatalf("process exit builds = %d, teams = %+v", builds-start, l.model.TeamPage.Sessions)
	}
}

// coopExecTeamAt is when the coop exec team fixtures send their first message.
var coopExecTeamAt = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// coopExecTeamPage is the Team view of the team plain, admitted by a live
// coop exec process. Its seats codex, pi and agy declare no role, and the
// messages are written as amq send writes them.
func coopExecTeamPage(t *testing.T, messages ...format.Message) (Model, ViewSpec) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	state := teamEvidenceFixture(t, "plain", teamSentEntries(t, messages...)...)
	publishCoopExecProcess(t, state.BaseRoot, "plain", "codex", startCoopExecProcess(t))
	model := state.Project(DefaultConfig(), coopExecTeamAt.Add(time.Hour), "test")
	model.Roster = []RosterSession{{Session: "plain", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "plain", Handle: "codex", Harness: "codex"}},
		{RosterEntry: RosterEntry{Session: "plain", Handle: "pi", Harness: "pi"}},
		{RosterEntry: RosterEntry{Session: "plain", Handle: "agy", Harness: "agy"}},
	}}}
	spec, err := SelectView(context.Background(), "team", state, &model, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(model.TeamPage.Sessions) != 1 || model.TeamPage.Sessions[0].Session != "plain" {
		t.Fatalf("coop teams = %+v", model.TeamPage.Sessions)
	}
	return model, spec
}

// Review finding: user report on the v0.303.0 board: a team started with
// amq coop exec declares no role. Its page said "No messages yet" while its
// seats had sent each other messages, and its header said "waits for you"
// for a question the conversation left out.
func TestCoopExecTeamShowsTheMessagesOfItsSeats(t *testing.T) {
	at := coopExecTeamAt
	model, spec := coopExecTeamPage(t,
		teamSent(t, "codex", "pi", "p2p/codex__pi", at, "", "", "The parser tests pass."),
		teamSent(t, "pi", "codex", "p2p/codex__pi", at.Add(time.Minute), "", "", "Reviewed. One change is needed."),
		teamSent(t, "codex", reservedHuman, "p2p/codex__user", at.Add(2*time.Minute), format.KindQuestion, "Ship the parser today?", "The change is in."),
		teamSent(t, "ghost", "codex", "p2p/codex__ghost", at.Add(3*time.Minute), "", "", "A mailbox that is not a seat of this team."),
	)
	conversation := model.TeamPage.Sessions[0].Conversation
	if conversation.LeadCount != 0 || len(conversation.Threads) != 1 || conversation.Threads[0].ID != "p2p/codex__pi" || len(conversation.Messages) != 2 {
		t.Fatalf("conversation of a team with no declared role = %+v", conversation)
	}
	for _, message := range conversation.Messages {
		if message.FromRole != "" || message.Badge != "?" {
			t.Errorf("a role was inferred for %s: %+v", message.From, message)
		}
	}
	if len(conversation.Questions) != 1 || conversation.Questions[0].Title != "Ship the parser today?" || !conversation.WaitingForOwner {
		t.Fatalf("questions of a team with no declared role = %+v", conversation.Questions)
	}
	var html strings.Builder
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"2 messages from 1 AMQ thread, oldest first.", "The parser tests pass.", "Reviewed. One change is needed.", "Ship the parser today?"} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("Team page lacks %q", want)
		}
	}
	for _, unwanted := range []string{"No messages yet", "A mailbox that is not a seat of this team."} {
		if strings.Contains(html.String(), unwanted) {
			t.Errorf("Team page shows %q", unwanted)
		}
	}
	machine, err := json.Marshal(spec.JSONFields(model))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(machine), `"threads":[{"id":"p2p/codex__pi"`) || !strings.Contains(string(machine), `"waiting_for_owner":true`) {
		t.Errorf("team JSON lacks the seats' thread or the waiting question: %s", machine)
	}
}

// Coop exec seats are named after their harness, so another team or another
// project often has a seat with the same handle. A message it sent into this
// team showed as a message of this team's seat.
func TestCoopExecTeamLeavesOutSendersWithTheSameHandleElsewhere(t *testing.T) {
	at := coopExecTeamAt
	// amq send --session plain, run in this team, stamps this team's session.
	own := teamSent(t, "codex", "pi", "p2p/codex__pi", at, "", "", "The parser tests pass.")
	own.Header.ReplyTo = "codex@plain"
	// The same send run in the team other stamps that session.
	otherTeam := teamSent(t, "codex", "pi", "p2p/codex__pi", at.Add(time.Minute), "", "", "Sent by the codex of another team.")
	otherTeam.Header.ReplyTo = "codex@other"
	// amq send --project from a session plain of another project stamps that project.
	otherProject := teamSent(t, "pi", "agy", "p2p/agy__pi", at.Add(2*time.Minute), "", "", "Sent by the pi of another project.")
	otherProject.Header.ReplyTo, otherProject.Header.ReplyProject, otherProject.Header.FromProject = "pi@plain", "elsewhere", "elsewhere"
	model, _ := coopExecTeamPage(t, own, otherTeam, otherProject)
	conversation := model.TeamPage.Sessions[0].Conversation
	if len(conversation.Threads) != 1 || conversation.Threads[0].ID != "p2p/codex__pi" || conversation.Threads[0].Read != 1 || len(conversation.Messages) != 1 {
		t.Fatalf("conversation with senders from elsewhere = %+v", conversation)
	}
	var html strings.Builder
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), "The parser tests pass.") || strings.Contains(html.String(), "Sent by the") {
		t.Errorf("Team page shows the wrong senders: own %v, from elsewhere %v", strings.Contains(html.String(), "The parser tests pass."), strings.Contains(html.String(), "Sent by the"))
	}
}

// The Inbox said the team had 2 questions for the owner and the team header
// said "waits for you", but the team chat showed none of them. The three
// now agree on the same questions.
func TestCoopExecTeamHeaderChatAndInboxAgreeOnWaits(t *testing.T) {
	at := coopExecTeamAt
	model, _ := coopExecTeamPage(t,
		teamSent(t, "codex", "pi", "p2p/codex__pi", at, "", "", "The parser tests pass."),
		teamSent(t, "codex", reservedHuman, "p2p/codex__user", at.Add(time.Minute), format.KindQuestion, "Ship the parser today?", "The change is in."),
		teamSent(t, "pi", reservedHuman, "p2p/pi__user", at.Add(2*time.Minute), format.KindQuestion, "Use the new cache?", "It halves the reads."),
	)
	var out strings.Builder
	if err := WriteHTML(&out, model, ""); err != nil {
		t.Fatal(err)
	}
	page := withoutEmbeddedAssets(out.String())
	// One team shows no team filter row, so count the cards the filter counts.
	if waiting := strings.Count(sourceBlock(t, page, `id="inbox"`, `data-inbox-panel="answered"`), `data-inbox-team="plain"`); waiting != 2 {
		t.Errorf("the Inbox holds %d waiting items of plain, want 2", waiting)
	}
	team := sourceBlock(t, page, `<article class="team-session" id="`+teamSessionID("plain")+`"`, "\n  </article>")
	if header := sourceBlock(t, team, `<div class="team-title">`, "</div>"); !strings.Contains(header, "waits for you") {
		t.Errorf("the team header does not say the team waits for you: %s", header)
	}
	if waits := strings.Count(team, `<article class="team-question waits">`); waits != 2 {
		t.Errorf("the team chat shows %d waiting questions, want 2", waits)
	}
	for _, title := range []string{"Ship the parser today?", "Use the new cache?"} {
		if !strings.Contains(team, title) {
			t.Errorf("the team chat lacks the question %q", title)
		}
	}
}
