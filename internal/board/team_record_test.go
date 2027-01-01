package board

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rootconfig "github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	teamlayer "github.com/avivsinai/agent-message-queue/internal/team"
)

func initTeamRecordRoot(t *testing.T, root string) {
	t.Helper()
	t.Setenv("AM_BASE_ROOT", root)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "meta", "config.json")
	if _, err := os.Stat(path); err == nil {
		return
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := rootconfig.WriteConfig(path, rootconfig.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
}

func writeTeamRecordAt(t *testing.T, root, session, repo, created string) {
	t.Helper()
	initTeamRecordRoot(t, root)
	if repo == "" {
		repo = filepath.Join(root, "repo")
	}
	record := teamlayer.Record{
		Schema: teamlayer.SchemaVersion, Name: session, Repo: repo, Session: session,
		State: "open", SubjectDigest: "sha256:" + strings.Repeat("a", 64),
		Lead: teamlayer.Seat{Handle: session + "-lead", Program: "pi", Worktree: filepath.Join(repo, "lead")},
		Coders: []teamlayer.Seat{
			{Handle: session + "-1", Program: "pi", Worktree: filepath.Join(repo, "builder"), Model: "provider/shared-model"},
			{Handle: session + "-2", Program: "codex", Worktree: filepath.Join(repo, "reviewer"), Model: "provider/shared-model"},
		},
		CreatedUTC: created,
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "extensions", "amq-team", "teams", session+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setTeamRecordState(t *testing.T, root, session, state string) {
	t.Helper()
	path := filepath.Join(root, "extensions", "amq-team", "teams", session+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record teamlayer.Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record.State = state
	if state == "closed" && record.ClosedUTC == "" {
		closed := "2026-12-03T09:00:00Z"
		record.ClosedUTC = closed
	}
	data, err = json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTeamUsesSharedRecordsAndHidesClosedTeamsWithoutManagedResume(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "checkout")
	const created = "2026-12-01T09:00:00Z"
	writeTeamRecordAt(t, root, "alpha", repo, created)
	facts, err := readTeamRecords(root)
	if err != nil || facts["alpha"].repo != "checkout" || facts["alpha"].created != created {
		t.Fatalf("shared record facts = %+v, err = %v", facts, err)
	}
	model := Model{Project: "unrelated-project", Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "builder", Role: "builder"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-lead", Role: "lead"}},
	}}}}
	(Snapshot{BaseRoot: root}).fillTeam(&model)
	if len(model.TeamPage.Sessions) != 1 || model.TeamPage.Sessions[0].Repo != "checkout" || model.TeamPage.Sessions[0].Created != created || model.TeamPage.Sessions[0].OwnerSendHandle != "alpha-lead" {
		t.Fatalf("shared record projection = %+v", model.TeamPage)
	}
	model.LaunchSessions = []SessionInfo{{Name: "alpha", Reboot: &LaunchRebootState{Status: "eligible", Generation: "restart-1"}}}
	(Snapshot{BaseRoot: root}).fillTeam(&model)
	if len(model.TeamPage.Sessions) != 1 || model.TeamPage.Sessions[0].Closed || model.TeamPage.Sessions[0].ResumeAction == nil {
		t.Fatalf("reboot-eligible open team was marked closed or lost Resume: %+v", model.TeamPage.Sessions)
	}
	model.LaunchSessions = nil
	setTeamRecordState(t, root, "alpha", "closed")
	(Snapshot{BaseRoot: root}).fillTeam(&model)
	if len(model.TeamPage.Sessions) != 0 || model.TeamPage.RecordReadError {
		t.Fatalf("closed team without managed resume was projected: %+v", model.TeamPage)
	}
	model.LaunchSessions = []SessionInfo{{Name: "alpha", Agents: []string{"builder"}, Close: &LaunchCloseState{Outcome: "action_required"}}}
	(Snapshot{BaseRoot: root}).fillTeam(&model)
	if len(model.TeamPage.Sessions) != 0 {
		t.Fatalf("closed team without a resumable launch was projected: %+v", model.TeamPage)
	}
	model.LaunchSessions = []SessionInfo{{Name: "alpha", Agents: []string{"builder"}, Close: &LaunchCloseState{Outcome: "already_closed"}}}
	model.Conversations = []Conversation{{Session: "alpha", Handle: "builder", ID: "saved-builder", Source: "launch", State: "ready"}}
	(Snapshot{BaseRoot: root}).fillTeam(&model)
	if len(model.TeamPage.Sessions) != 1 || model.TeamPage.Sessions[0].ResumeAction == nil || !model.TeamPage.Sessions[0].ResumeAction.Enabled {
		t.Fatalf("closed managed team lost Resume: %+v", model.TeamPage)
	}
	closed := model.TeamPage.Sessions[0]
	if !closed.Closed || closed.OwnerSendHandle != "" || closed.LeadSession != nil {
		t.Fatalf("closed managed team retained lead authority: %+v", closed)
	}
	if facts := teamSessionFacts(closed); strings.Contains(facts, "open since") {
		t.Fatalf("closed managed team retained open-since fact: %q", facts)
	}
	if fields := teamViewFields(model); len(fields["teams"].([]TeamSessionPage)) != 0 {
		t.Fatalf("closed managed team entered JSON: %+v", fields)
	}
	var text strings.Builder
	writeTeam(&text, model.TeamPage)
	if strings.Contains(text.String(), "alpha (#team/alpha)") {
		t.Fatalf("closed managed team entered text: %s", text.String())
	}
	// With only a closed team, Teams does not say "No teams yet" above the
	// closed team it lists.
	var page strings.Builder
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	teams := viewHTML(t, withoutEmbeddedAssets(page.String()), `<section class="view view-team"`)
	if !strings.Contains(teams, `<p class="org-empty" data-team-org-empty>No teams are open. Ask the coordinator to start one, or use Resume team below.</p>`) || strings.Contains(teams, "No teams yet") || strings.Contains(teams, "amq team new") || !strings.Contains(teams, `<h2 class="list-heading">Closed teams</h2>`) {
		t.Fatalf("Teams with only a closed team = %s", teams)
	}
}

func TestLiveRefreshesEveryTeamRecordChange(t *testing.T) {
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	build := l.Build
	root := t.TempDir()
	l.Build = func(ctx context.Context, cfg FileConfig) Model {
		model := build(ctx, cfg)
		model.BaseRoot, model.Project = root, "test"
		model.Roster = []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", Role: "coder"}}}}}
		facts, _ := readTeamRecords(root)
		record, ok := facts["s1"]
		if !ok || record.closed {
			model.TeamPage = TeamViewPage{Sessions: []TeamSessionPage{}}
			return model
		}
		model.TeamPage = TeamViewPage{Sessions: []TeamSessionPage{{Session: "s1", Created: record.created, Repo: record.repo}}}
		return model
	}
	writeTeamRecordAt(t, root, "s1", "", "")
	l.ReadRequests()
	// This fixture models unchanged queue facts. Only record facts need a
	// fresh projection.
	l.ReadyBytes = func(context.Context, Config, uint64, int64) bool { return true }
	l.Refresh(context.Background())
	start := builds
	steps := []struct {
		repo, created, state, wantRepo, wantCreated string
	}{
		{created: "2026-12-01T09:00:00Z", wantRepo: "repo", wantCreated: "2026-12-01T09:00:00Z"},
		{created: "2026-12-02T09:00:00Z", wantRepo: "repo", wantCreated: "2026-12-02T09:00:00Z"},
		{repo: filepath.Join(root, "repository"), created: "2026-12-02T09:00:00Z", wantRepo: "repository", wantCreated: "2026-12-02T09:00:00Z"},
		{repo: filepath.Join(root, "repository"), created: "2026-12-02T09:00:00Z", state: "closed"},
	}
	for i, step := range steps {
		writeTeamRecordAt(t, root, "s1", step.repo, step.created)
		if step.state != "" {
			setTeamRecordState(t, root, "s1", step.state)
		}
		l.Refresh(context.Background())
		if got := len(l.model.TeamPage.Sessions); got != 0 {
			if got != 1 || l.model.TeamPage.Sessions[0].Repo != step.wantRepo || l.model.TeamPage.Sessions[0].Created != step.wantCreated {
				t.Fatalf("record projection = %+v, want repo %q and creation %q", l.model.TeamPage.Sessions, step.wantRepo, step.wantCreated)
			}
		} else if step.state != "closed" {
			facts, err := readTeamRecords(root)
			t.Fatalf("step %d lost its open team: %+v; records = %+v, err = %v", i, l.model.TeamPage, facts, err)
		}
		if builds != start+i+1 {
			t.Fatalf("record %d caused %d builds", i+1, builds)
		}
	}
	l.Refresh(context.Background())
	if builds != start+len(steps) {
		t.Fatalf("unchanged record caused an extra build: %d", builds)
	}
}

func TestLiveClosedResumableTeamReusesUnchangedPublication(t *testing.T) {
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	build := l.Build
	root := t.TempDir()
	const created = "2026-12-01T09:00:00Z"
	l.Build = func(ctx context.Context, cfg FileConfig) Model {
		model := build(ctx, cfg)
		model.BaseRoot, model.Project = root, "test"
		model.Roster = []RosterSession{{Session: "s1", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "s1", Handle: "worker", Role: "coder"}}}}}
		model.TeamPage = TeamViewPage{Sessions: []TeamSessionPage{{Session: "s1", Repo: "repo", Created: created, Closed: true}}}
		return model
	}
	writeTeamRecordAt(t, root, "s1", "", created)
	setTeamRecordState(t, root, "s1", "closed")
	l.ReadRequests()
	l.ReadyBytes = func(context.Context, Config, uint64, int64) bool { return true }
	l.Refresh(context.Background())
	if !l.teamRecordsReady() {
		records, err := readTeamRecords(root)
		t.Fatalf("closed resumable team is not cache-ready: page=%+v records=%+v err=%v", l.model.TeamPage, records, err)
	}
	start := builds
	for range 5 {
		l.Refresh(context.Background())
	}
	if builds != start {
		t.Fatalf("unchanged closed resumable team caused %d rebuilds", builds-start)
	}
}

func TestLiveRoleLessAndRecordOnlyTeamsReuseUnchangedPublication(t *testing.T) {
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	build := l.Build
	root := t.TempDir()
	writeTeamRecordAt(t, root, "omega", "", "2026-12-01T09:00:00Z")
	writeTeamRecordAt(t, root, "empty", "", "2026-12-01T09:00:00Z")
	roster := []RosterSession{
		{Session: "omega", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "omega", Handle: "omega-lead"}},
			{RosterEntry: RosterEntry{Session: "omega", Handle: "omega-1"}},
		}},
		{Session: "plain", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "plain", Handle: "plain-other"}}}},
		{Session: "roster", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "roster", Handle: "roster-lead", Role: "lead"}}}},
	}
	writeLaunchedTeamTicketsForModel(t, root, Model{Roster: roster[1:3]})
	l.Build = func(ctx context.Context, cfg FileConfig) Model {
		model := build(ctx, cfg)
		model.BaseRoot, model.Project = root, "test"
		model.Roster = roster
		model.Stations = []Station{
			{Session: "omega", Handle: "omega-lead", State: StationWorking},
			{Session: "omega", Handle: "omega-1", State: StationWorking},
		}
		(Snapshot{BaseRoot: root}).fillTeam(&model)
		return model
	}
	l.ReadRequests()
	l.ReadyBytes = func(context.Context, Config, uint64, int64) bool { return true }
	l.Refresh(context.Background())
	if !l.teamRecordsReady() {
		t.Fatalf("role-less and record-only teams are not cache-ready: %+v", l.model.TeamPage)
	}
	start := builds
	for range 5 {
		l.Refresh(context.Background())
	}
	if builds != start {
		t.Fatalf("unchanged role-less and record-only teams caused %d rebuilds", builds-start)
	}
	if err := os.Remove(launch.ExecutionTicketPath(filepath.Join(root, "roster"), "roster-lead")); err != nil {
		t.Fatal(err)
	}
	if l.teamRecordsReady() {
		t.Fatal("removed launch ticket left the stale chart cache ready")
	}
	l.Refresh(context.Background())
	if builds != start+1 || !l.teamRecordsReady() {
		t.Fatalf("ticket removal caused %d rebuilds; cache ready = %t", builds-start, l.teamRecordsReady())
	}
	writeLaunchedTeamTicketsForModel(t, root, Model{Roster: []RosterSession{roster[2]}})
	if err := os.Chmod(launch.ExecutionTicketPath(filepath.Join(root, "roster"), "roster-lead"), 0o644); err != nil {
		t.Fatal(err)
	}
	if l.teamRecordsReady() {
		t.Fatal("unreadable ticket left the stale roster-only cache ready")
	}
	l.Refresh(context.Background())
	if builds != start+2 || !l.teamRecordsReady() {
		t.Fatalf("unreadable ticket caused %d rebuilds; cache ready = %t", builds-start, l.teamRecordsReady())
	}
	foundNote := false
	for _, session := range l.model.TeamPage.Sessions {
		if session.Session == "roster" && len(session.ThreadErrors) == 1 && session.ThreadErrors[0] == "launch ticket for roster could not be read" {
			foundNote = true
		}
	}
	if !foundNote {
		t.Fatalf("unreadable ticket note missing after refresh: %+v", l.model.TeamPage.Sessions)
	}
	start = builds
	for range 5 {
		l.Refresh(context.Background())
	}
	if builds != start {
		t.Fatalf("unchanged unreadable ticket caused %d rebuilds", builds-start)
	}
}

func TestLivePlainLaunchCloseInvalidatesRetainedView(t *testing.T) {
	var logs []string
	var builds int
	l := liveFixture(t, filepath.Join(t.TempDir(), ConfigFile), &logs, &builds)
	build := l.Build
	root := t.TempDir()
	roster := []RosterSession{{Session: "plain", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "plain", Handle: "plain-lead", Role: "lead"}},
	}}}
	writeLaunchedTeamTicketsForModel(t, root, Model{Roster: roster})
	launchInfo := SessionInfo{Name: "plain", Agents: []string{"plain-lead"}, Close: &LaunchCloseState{Outcome: "would_close", Generation: "generation-1"}}
	publishedGeneration := uint64(1)
	l.Build = func(ctx context.Context, cfg FileConfig) Model {
		model := build(ctx, cfg)
		model.Generation = publishedGeneration
		model.BaseRoot, model.Roster = root, roster
		model.LaunchSessions = []SessionInfo{launchInfo}
		(Snapshot{BaseRoot: root}).fillTeam(&model)
		return model
	}
	l.ReadRequests()
	l.ReadyBytes = func(_ context.Context, _ Config, generation uint64, _ int64) bool {
		return generation == publishedGeneration
	}
	l.Refresh(context.Background())
	if l.model.TeamPage.Org == nil {
		t.Fatalf("open launch has no chart: %+v", l.model.TeamPage)
	}
	start := builds
	launchInfo.Close.Outcome = "already_closed"
	launchInfo.Close.Generation = ""
	publishedGeneration = 2
	l.Refresh(context.Background())
	if builds != start+1 || l.model.TeamPage.Org != nil {
		t.Fatalf("closed launch rebuilds = %d, chart = %+v", builds-start, l.model.TeamPage.Org)
	}
	if len(l.model.TeamPage.Sessions) != 1 || l.model.TeamPage.Sessions[0].ResumeAction == nil {
		t.Fatalf("closed launch lost its resume action: %+v", l.model.TeamPage.Sessions)
	}
	var rendered strings.Builder
	if err := writeLiveHTML(&rendered, l.model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered.String(), `data-launch-start="resume.session"`) || !strings.Contains(rendered.String(), ">Resume team</button>") {
		t.Fatalf("closed launch lost its resume link")
	}
}

func TestAnUnreadableTeamRecordIsScopedToItsSession(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "good", "", "2026-12-01T09:00:00Z")
	path := filepath.Join(root, "extensions", "amq-team", "teams", "broken.json")
	if err := os.WriteFile(path, []byte(`{"schema":`), 0o600); err != nil {
		t.Fatal(err)
	}
	model := Model{Roster: []RosterSession{
		{Session: "good", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "good", Handle: "good-lead", Role: "lead"}}}},
		{Session: "broken", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "broken", Handle: "broken-lead", Role: "lead"}}}},
	}}
	(Snapshot{BaseRoot: root}).fillTeam(&model)
	if model.TeamPage.RecordReadError || len(model.TeamPage.Sessions) != 2 {
		t.Fatalf("one record error disabled every team: %+v", model.TeamPage)
	}
	pages := make(map[string]TeamSessionPage)
	for _, session := range model.TeamPage.Sessions {
		pages[session.Session] = session
	}
	good, bad := pages["good"], pages["broken"]
	if good.RecordReadError || good.OwnerSendSession != "good" || good.OwnerSendHandle != "good-lead" {
		t.Fatalf("good team lost its facts or composer: %+v", good)
	}
	if !bad.RecordReadError || bad.OwnerSendSession != "" || bad.OwnerSendHandle != "" {
		t.Fatalf("unreadable team retained owner-send authority: %+v", bad)
	}
	var rendered strings.Builder
	if err := writeLiveHTML(&rendered, model, "fixture-write-authority", ""); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`id="team/good"`, `data-session="good" data-handle="good-lead"`, `id="team/broken"`, "record unreadable"} {
		if !strings.Contains(rendered.String(), expected) {
			t.Errorf("rendered Team lacks %q", expected)
		}
	}
	if strings.Contains(rendered.String(), `data-session="broken"`) {
		t.Fatal("unreadable team kept a send composer")
	}
	var text strings.Builder
	writeTeam(&text, model.TeamPage)
	if !strings.Contains(text.String(), "record unreadable") {
		t.Fatalf("text Team reports no local record error:\n%s", text.String())
	}
}

func TestReadTeamRecordsRefusesAnUnpinnedRoot(t *testing.T) {
	if _, err := readTeamRecords(""); err == nil {
		t.Fatal("an unpinned root was accepted")
	}
}
