package board

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestTeamOrgRealDeclarationReachesServedPage(t *testing.T) {
	root := t.TempDir()
	const created = "2026-12-01T09:00:00Z"
	writeTeamRecordAt(t, root, "alpha", "", created)
	writeTeamRecordAt(t, root, "beta", "", created)
	setTeamRecordState(t, root, "beta", "closed")
	if err := os.WriteFile(filepath.Join(root, "extensions", "amq-team", "teams", "broken.json"), []byte(`{"schema":`), 0o600); err != nil {
		t.Fatal(err)
	}
	parsed, err := launch.ParseProjectConfig(filepath.Join(root, ".amq", "launch.json"), []byte(`{
		"schema":1,
		"default_session":"alpha",
		"agents":[
			{"handle":"alpha-lead","command":["pi","--model","lead-model"]},
			{"handle":"alpha-1","command":["pi","--model","coder-one-model"]},
			{"handle":"alpha-2","command":["pi","--model","coder-two-model"]},
			{"handle":"alpha-coordinator","command":["claude","--model","coordinator-model"]}
		],
		"consultants":[
			{"n":1,"program":"claude","model":"consultant-one-model"},
			{"n":2,"program":"codex","model":"consultant-two-model"}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	m := Model{Project: "demo", BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig()}
	var alphaAgents []RosterAgent
	for _, declared := range parsed.Agents {
		model := ""
		for i := 0; i+1 < len(declared.Command); i++ {
			if declared.Command[i] == "--model" {
				model = declared.Command[i+1]
			}
		}
		role := declared.LaunchRole
		switch declared.Handle {
		case "alpha-lead":
			role = "lead"
		case "alpha-1", "alpha-2":
			role = "coder"
		case "alpha-coordinator":
			role = "coordinator"
		}
		alphaAgents = append(alphaAgents, RosterAgent{RosterEntry: RosterEntry{
			Session: "alpha", Handle: declared.Handle, Role: role, Model: model, Harness: declared.Adapter,
			ValidHandle: true, Counted: true, PresenceStatus: "running", PresenceSource: "terminal", PresenceAt: now,
			LastReadAt: now, LastSentAt: now,
		}})
	}
	m.Roster = []RosterSession{
		{Session: "alpha", Agents: alphaAgents},
		{Session: "beta", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "beta", Handle: "beta-lead", Role: "lead", Model: "beta-model", ValidHandle: true}}}},
		{Session: "broken", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "broken", Handle: "broken-lead", Role: "lead", Model: "broken-model", ValidHandle: true}}}},
	}
	for _, group := range m.Roster {
		for _, agent := range group.Agents {
			m.Stations = append(m.Stations, newStation(&m, agent, false, now, m.Config, now))
		}
	}
	m.Asks = []Ask{
		{
			Key: "q0", Kind: "question", Human: true, Subject: "Coordinator decision", Opened: now.Add(-2 * time.Minute),
			From: Participant{Session: "alpha", Handle: "alpha-coordinator"}, Owner: Participant{Handle: "user"},
		},
		{
			Key: "q1", Kind: "question", Human: true, Subject: "Need a decision", Opened: now.Add(-time.Minute),
			From: Participant{Session: "alpha", Handle: "alpha-consultant-2"}, Owner: Participant{Handle: "user"},
		},
	}
	m.Inbox.Items = []OwnerItem{
		{ID: "q0", Kind: "question", Title: "Coordinator decision"},
		{ID: "q1", Kind: "question", Title: "Need a decision"},
	}
	snapshot := Snapshot{BaseRoot: root, Messages: map[string]Message{
		"q0": {Key: "q0", ID: "q0", Session: "alpha", From: "alpha-coordinator", Kind: "question", Subject: "Coordinator decision"},
		"q1": {Key: "q1", ID: "q1", Session: "alpha", From: "alpha-consultant-2", Kind: "question", Subject: "Need a decision"},
	}}
	snapshot.fillTeam(&m)
	org := m.TeamPage.Org
	if org == nil || len(org.Teams) != 2 {
		t.Fatalf("open and broken chart teams = %+v", org)
	}
	var alpha *TeamOrgTeam
	for i := range org.Teams {
		if org.Teams[i].Session == "alpha" {
			alpha = &org.Teams[i]
		}
		if org.Teams[i].Session == "beta" {
			t.Fatal("closed team entered the chart")
		}
	}
	if alpha == nil || org.Root == nil || org.Root.Handle != "alpha-coordinator" || org.Root.Model != "coordinator-model" {
		t.Fatalf("alpha coordinator = %+v", org.Root)
	}
	if org.Root.WaitingCount != 1 || org.Root.State != "waits" || org.Root.Target != inboxAnchor("q0") {
		t.Fatalf("waiting coordinator = %+v", org.Root)
	}
	if len(alpha.Leads) != 1 || len(alpha.Consultants) != 2 || len(alpha.Coders) != 2 {
		t.Fatalf("alpha hierarchy = %+v", alpha)
	}
	for _, page := range m.TeamPage.Sessions {
		if page.Session != "alpha" {
			continue
		}
		for _, agent := range page.Agents {
			if agent.Role == "consultant" && (agent.RoleLabel != "Consultant" || agent.ModelChange != nil) {
				t.Fatalf("consultant card gained coder behavior: %+v", agent)
			}
		}
	}
	if alpha.Consultants[0].Handle != "alpha-consultant-1" || alpha.Consultants[1].Handle != "alpha-consultant-2" {
		t.Fatalf("consultant declaration order = %+v", alpha.Consultants)
	}
	waiting := alpha.Consultants[1]
	if waiting.WaitingCount != 1 || waiting.State != "waits" || waiting.StateWord != "waits for you" || waiting.Target != inboxAnchor("q1") {
		t.Fatalf("waiting consultant = %+v", waiting)
	}
	if org.Root.WaitingCount != waiting.WaitingCount || (org.Root.Target == "") != (waiting.Target == "") {
		t.Fatalf("coordinator and seat wait rules differ: coordinator=%+v seat=%+v", org.Root, waiting)
	}
	if alpha.Leads[0].Target != "" {
		t.Fatalf("team lead acquired a removed Floor target = %q", alpha.Leads[0].Target)
	}
	before, err := json.Marshal(buildTeamOrg(m))
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(buildTeamOrg(m))
	if err != nil || string(before) != string(after) {
		t.Fatalf("projection is not idempotent: %s != %s, %v", before, after, err)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	if got := strings.Count(html, `aria-label="Team chart" data-team-org-tree`); got != 1 {
		t.Fatalf("chart tree count = %d", got)
	}
	if got := strings.Count(html, "data-team-org-node "); got != 6 {
		t.Fatalf("chart node count = %d, want coordinator + lead + two consultants + two coders", got)
	}
	if got := strings.Count(html, `<li class="team-org-root">`); got != 1 {
		t.Fatalf("coordinator root count = %d, want one above all teams", got)
	}
	for _, want := range []string{
		`data-team-org-session="alpha"`, `data-team-org-session="broken"`, `data-team-session="alpha"`,
		"alpha-coordinator", "alpha-consultant-1", "alpha-consultant-2", "1 question",
		"record unreadable; hierarchy unavailable.", "data-team-org-error>", "data-team-org-summary", "data-team-org-legend", `href="#` + inboxAnchor("q1") + `"`,
		".team-org-tree li li::before", ".team-org-root::before", ".team-org-team::after", ".team-org-leads, .team-org-consultants { flex: 1 1 0; }", "@media (max-width: 600px)",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("served page lacks %q", want)
		}
	}
	if strings.Contains(html, `data-team-org-session="beta"`) {
		t.Error("closed team has a chart entry")
	}
	fields, err := json.Marshal(teamViewFields(m))
	if err != nil || !strings.Contains(string(fields), `"waiting_count":1`) || !strings.Contains(string(fields), `"state_word":"waits for you"`) {
		t.Fatalf("JSON chart does not agree: %s, %v", fields, err)
	}
	var text strings.Builder
	writeTeam(&text, m.TeamPage)
	if !strings.Contains(text.String(), "Team chart") || !strings.Contains(text.String(), "alpha-consultant-2 · consultant-two-model — waits for you — 1 question") {
		t.Fatalf("text chart does not agree: %s", text.String())
	}
}

func TestTeamOrgPreservesRawModelWithDisplayLabel(t *testing.T) {
	face := teamAgentFace{Handle: "alpha-lead", Model: "declared/raw-model", modelDisplay: "declared display label",
		ObservedModel: &ObservedModel{Model: "observed/raw-model"}}
	node := teamOrgNodeFromFace(teamOrgIndex{}, "alpha", face)
	// The published model field contains only the declaration; the label is additive.
	if node.Model != "declared/raw-model" {
		t.Fatalf("chart model = %q, want declared raw model", node.Model)
	}
	raw, err := json.Marshal(node)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil || fields["model_label"] != "declared display label" {
		t.Fatalf("chart JSON = %s, %v", raw, err)
	}
	face.Model = ""
	face.modelDisplay = DeclaredModelLabel(face.Model, face.ObservedModel)
	node = teamOrgNodeFromFace(teamOrgIndex{}, "alpha", face)
	if node.Model != "" {
		t.Fatalf("chart model without declaration = %q, want empty", node.Model)
	}
	raw, err = json.Marshal(node)
	if err != nil {
		t.Fatal(err)
	}
	fields = nil
	if err := json.Unmarshal(raw, &fields); err != nil || fields["model_label"] != "observed/raw-model" {
		t.Fatalf("chart JSON without declaration = %s, %v", raw, err)
	}
	if _, ok := fields["model"]; ok {
		t.Fatalf("chart JSON without declaration contains model: %s", raw)
	}
}

func TestTeamOrgUsesOneRecordedRootForAllSessions(t *testing.T) {
	m := Model{Roster: []RosterSession{{Quiet: []RosterAgent{{RosterEntry: RosterEntry{Handle: "hub", Role: "coordinator", Model: "opus"}}}}},
		Stations: []Station{{Handle: "hub", State: StationWorking}},
		TeamPage: TeamViewPage{recordsPresent: true},
	}
	for _, session := range []string{"alpha", "beta"} {
		m.TeamPage.Sessions = append(m.TeamPage.Sessions, TeamSessionPage{
			Session: session, Conversation: TeamConversation{Coordinator: "hub", CoordinatorStatus: "recorded", CoordinatorCount: 1},
			Agents: []teamAgentFace{{Handle: session + "-lead", Role: "lead", State: "quiet"}},
		})
	}
	org := buildTeamOrg(m)
	if org == nil || len(org.Teams) != 2 {
		t.Fatalf("chart = %+v", org)
	}
	if org.Root == nil || org.Root.Handle != "hub" || org.Root.Target != "" {
		t.Fatalf("shared root = %+v", org.Root)
	}
	m.TeamPage.Org = org
	org.QuestionNote = "Questions could not be fully read."
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	if !strings.Contains(html, `id="team-coordinator"`) || !strings.Contains(html, "Head of the fleet") {
		t.Fatal("server-rendered coordinator section is missing")
	}
	// The coordinator remains server-visible without Canvas; no Floor link remains.
	if strings.Contains(html, `data-team-coordinator hidden`) || strings.Contains(html, "Open Floor") || strings.Contains(html, "Open Inbox") {
		t.Fatal("coordinator server visibility or Floor target is wrong")
	}
	if !strings.Contains(html, "at least 0 waiting questions") {
		t.Fatal("partial coordinator question coverage lost the at-least qualifier")
	}
	if at := strings.Index(html, "<script"); at >= 0 {
		html = html[:at]
	}
	if strings.Contains(html, "data-team-org-open") {
		t.Fatal("no-JavaScript markup contains a dead panel button")
	}
	org.Root.WaitingCount = 1
	org.Root.Target = inboxAnchor("q1")
	org.Root.HTMLTarget = org.Root.Target
	inboxLink := `<a href="#` + org.Root.Target + `">Open Inbox</a>`
	page.Reset()
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), inboxLink) || strings.Contains(page.String(), "Open Floor") {
		t.Fatal("coordinator waiting target is labelled Floor")
	}
}

func TestTeamOrgCoordinatorNotesRetainEverySeat(t *testing.T) {
	for _, test := range []struct {
		status string
		count  int
		note   string
	}{
		{status: "missing", note: "no coordinator recorded"},
		{status: "ambiguous", count: 2, note: "2 coordinators recorded"},
	} {
		t.Run(test.status, func(t *testing.T) {
			m := Model{TeamPage: TeamViewPage{recordsPresent: true, Sessions: []TeamSessionPage{{
				Session: "alpha", Conversation: TeamConversation{CoordinatorStatus: test.status, CoordinatorCount: test.count, LeadCount: 1},
				Agents: []teamAgentFace{
					{Handle: "lead", Role: "lead", State: "quiet"},
					{Handle: "consultant", Role: "consultant", State: "working"},
					{Handle: "alpha-consultant-99", Role: "coder", State: "off"},
					{Handle: "legacy-consultant", Role: "", State: "unknown"},
				},
			}}}}
			org := buildTeamOrg(m)
			if org == nil || len(org.Teams) != 1 {
				t.Fatalf("chart = %+v", org)
			}
			team := org.Teams[0]
			if org.Root != nil || org.CoordinatorNote != test.note {
				t.Fatalf("coordinator = %+v, note = %q", org.Root, org.CoordinatorNote)
			}
			if len(team.Leads) != 1 || len(team.Consultants) != 1 || len(team.Coders) != 1 || len(team.Others) != 1 {
				t.Fatalf("a seat was dropped: %+v", team)
			}
			if team.Coders[0].Handle != "alpha-consultant-99" {
				t.Fatalf("handle text overrode the declared role: %+v", team.Coders)
			}
			if team.Others[0].Handle != "legacy-consultant" || team.Coders[0].Target != "" || team.Others[0].Target != "" {
				t.Fatalf("missing roles or stations gained a target: %+v", team)
			}
		})
	}
}

// Regression: #2682 cards review, dialog objects with none or not_assessed states must not report a waiting prompt.
func TestTeamOrgPromptStateRequiresMarkerSource(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	opened := now.Add(-30 * time.Minute).Format(time.RFC3339)
	cases := []struct {
		handle, dialog, want string
		retained             bool
	}{
		{"s-open", "open", "waits on a prompt", false},
		{"s-unconfirmed", "unconfirmed", "prompt state not confirmed", false},
		{"s-retained", "open", "prompt state not confirmed", true},
		{"s-none", "none", "prompt state not reported", false},
		{"s-notassessed", "not_assessed", "prompt state not reported", false},
		{"s-nil", "", "prompt state not reported", false},
	}
	var stations []Station
	agents := []teamAgentFace{{Handle: "lead-a", Role: "lead", State: "working"}}
	for _, test := range cases {
		agent := RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: test.handle, ValidHandle: true, Counted: true,
			PresenceSource: "notifier_live", RetainedDialog: test.retained}}
		if test.dialog != "" {
			agent.Dialog = &RosterDialog{State: test.dialog, OpenedAt: opened}
		}
		station := newStation(&Model{}, agent, true, now, cfg, now)
		stations = append(stations, station)
		face := teamAgentFace{Handle: test.handle, Role: "coder", State: string(station.State)}
		if test.handle == "s-nil" {
			face.Waiting = []TeamOwnerQuestion{{ID: "owner-question"}}
		}
		agents = append(agents, face)
	}
	m := Model{Config: cfg, GeneratedAt: now, TeamPage: TeamViewPage{recordsPresent: true,
		Sessions: []TeamSessionPage{{Session: "alpha", Agents: agents}}}, Stations: stations}
	org := buildTeamOrg(m)
	if org == nil || len(org.Teams) != 1 || len(org.Teams[0].Coders) != len(cases) {
		t.Fatalf("chart = %+v", org)
	}
	m.TeamPage.Org = org
	for i, test := range cases {
		if got := org.Teams[0].Coders[i].PromptNote; got != test.want {
			t.Errorf("%s prompt note = %q, want %q", test.handle, got, test.want)
		}
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	start := strings.Index(html, `<section class="team-org"`)
	if start < 0 {
		t.Fatal("chart section is missing")
	}
	end := strings.Index(html[start:], `</section>`)
	if end < 0 {
		t.Fatal("chart section is missing")
	}
	chart := html[start : start+end]
	if !strings.Contains(chart, "prompt state not reported") || strings.Contains(chart, "no prompt") {
		t.Fatalf("unmeasured prompt text is untruthful or missing")
	}
	if !strings.Contains(chart, `<span class="team-org-lead-team">alpha</span>`) || strings.Contains(chart, `<span class="team-org-name">alpha</span>`) {
		t.Fatalf("lead card does not name its team, or a duplicate header remains")
	}
}

func TestTeamOrgNamesLeadAndSeatGaps(t *testing.T) {
	m := Model{TeamPage: TeamViewPage{recordsPresent: true, Sessions: []TeamSessionPage{
		{Session: "two-leads", Conversation: TeamConversation{LeadStatus: "ambiguous", LeadCount: 2}, Agents: []teamAgentFace{
			{Handle: "lead-a", Role: "lead", State: "unknown"},
			{Handle: "lead-b", Role: "lead", State: "unknown"},
		}},
		{Session: "one-lead-ambiguous", Conversation: TeamConversation{LeadStatus: "ambiguous", LeadCount: 2}, Agents: []teamAgentFace{
			{Handle: "lead-c", Role: "lead", State: "unknown"},
		}},
		{Session: "empty"},
	}}}
	org := buildTeamOrg(m)
	if org == nil || len(org.Teams) != 3 {
		t.Fatalf("chart = %+v", org)
	}
	if got := org.Teams[0].LeadNote; got != "2 leads: ambiguous" {
		t.Fatalf("ambiguous lead note = %q", got)
	}
	if got := org.Teams[2]; got.LeadNote != "no lead recorded" || got.SeatNote != "no seats" {
		t.Fatalf("empty team notes = %+v", got)
	}
	m.TeamPage.Org = org
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	// #2682 cards review: an ambiguous lead count keeps the team name outside every lead card.
	for _, name := range []string{"two-leads", "one-lead-ambiguous"} {
		if !strings.Contains(page.String(), `<span class="team-org-name">`+name+`</span>`) || strings.Contains(page.String(), `<span class="team-org-lead-team">`+name+`</span>`) {
			t.Errorf("ambiguous team %q lost its separate name header", name)
		}
	}
}

func TestTeamOrgFillTeamKeepsRecordOnlyOpenAndBrokenTeams(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "empty", "", "2026-12-01T09:00:00Z")
	if err := os.WriteFile(filepath.Join(root, "extensions", "amq-team", "teams", "broken.json"), []byte(`{"schema":`), 0o600); err != nil {
		t.Fatal(err)
	}
	m := Model{BaseRoot: root, GeneratedAt: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC), Config: DefaultConfig()}
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	if len(m.TeamPage.Sessions) != 2 || m.TeamPage.Org == nil || len(m.TeamPage.Org.Teams) != 2 {
		t.Fatalf("record-only sessions = %+v", m.TeamPage)
	}
	broken, empty := m.TeamPage.Org.Teams[0], m.TeamPage.Org.Teams[1]
	if broken.Session != "broken" || !broken.RecordReadError {
		t.Fatalf("seatless broken record = %+v", broken)
	}
	if empty.Session != "empty" || empty.SeatNote != "no seats" || empty.LeadNote != "no lead recorded" || len(empty.Leads)+len(empty.Coders)+len(empty.Consultants)+len(empty.Others) != 0 {
		t.Fatalf("seatless open record = %+v", empty)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data-team-org-session="broken"`, `data-team-org-session="empty"`, "data-team-org-error>", "no seats", "no lead recorded"} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("record-only page lacks %q", want)
		}
	}
}

func TestTeamOrgFillTeamKeepsRoleLessRecordSeats(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "omega", "", "2026-12-01T09:00:00Z")
	writeTeamRecordAt(t, root, "psi", "", "2026-12-01T09:00:00Z")
	setTeamRecordState(t, root, "psi", "closed")
	writeTeamRecordAt(t, root, "tau", "", "2026-12-01T09:00:00Z")
	setTeamRecordState(t, root, "tau", "closed")
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	if err := os.WriteFile(filepath.Join(root, "extensions", "amq-team", "teams", "broken.json"), []byte(`{"schema":`), 0o600); err != nil {
		t.Fatal(err)
	}
	m := Model{
		BaseRoot: root, GeneratedAt: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC), Config: DefaultConfig(),
		Roster: []RosterSession{
			{Session: "omega", Agents: []RosterAgent{
				{RosterEntry: RosterEntry{Session: "omega", Handle: "omega-lead"}},
				{RosterEntry: RosterEntry{Session: "omega", Handle: "omega-1"}},
				{RosterEntry: RosterEntry{Session: "omega", Handle: "omega-unmeasured"}},
			}},
			{Session: "psi", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "psi", Handle: "psi-lead"}}}},
			{Session: "tau", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "tau", Handle: "tau-unmeasured"}}}},
			{Session: "sigma", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "sigma", Handle: "sigma-unmeasured"}}}},
			{Session: "broken", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "broken", Handle: "broken-unmeasured"}}}},
			{Session: "alpha", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-1", Role: "coder"}}}},
			{Session: "rho", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "rho", Handle: "rho-lead"}}}},
		},
		Stations: []Station{
			{Session: "omega", Handle: "omega-lead", State: StationWorking},
			{Session: "omega", Handle: "omega-1", State: StationWorking},
			{Session: "psi", Handle: "psi-lead", State: StationWorking},
			{Session: "alpha", Handle: "alpha-1", State: StationWorking},
			{Session: "rho", Handle: "rho-lead", State: StationWorking},
		},
	}
	snapshot := Snapshot{BaseRoot: root}
	snapshot.prepareCoders(&m)
	if m.Coders == nil || len(m.Coders.Rows) != 1 || m.Coders.Rows[0].Handle != "alpha-1" {
		t.Fatalf("Coders page changed with Team role recovery: %+v", m.Coders)
	}
	snapshot.fillTeam(&m)
	var sessionNames []string
	for _, session := range m.TeamPage.Sessions {
		sessionNames = append(sessionNames, session.Session)
	}
	if strings.Join(sessionNames, ",") != "alpha,omega,broken" {
		t.Fatalf("open, closed, unreadable, and record-less role-less sessions = %v", sessionNames)
	}
	for _, session := range m.TeamPage.Sessions {
		if session.Session == "broken" && (!session.RecordReadError || len(session.Agents) != 0) {
			t.Fatalf("unreadable record gained a seat or lost its read error: %+v", session)
		}
	}
	if m.TeamPage.Org == nil {
		t.Fatal("open role-less records have no chart")
	}
	var team *TeamOrgTeam
	for i := range m.TeamPage.Org.Teams {
		switch m.TeamPage.Org.Teams[i].Session {
		case "psi":
			t.Fatal("closed role-less record entered Team chart")
		case "tau":
			t.Fatal("unmeasured seat with a closed record entered Team chart")
		case "sigma":
			t.Fatal("unmeasured seat without a record entered Team chart")
		}
		if m.TeamPage.Org.Teams[i].Session == "omega" {
			team = &m.TeamPage.Org.Teams[i]
		}
	}
	if team == nil || team.LeadNote != "no lead recorded" || team.SeatNote != "" || len(team.Others) != 3 || len(team.Coders) != 0 {
		t.Fatalf("role-less team classification = %+v", team)
	}
	for _, seat := range team.Others {
		if seat.Handle == "omega-unmeasured" {
			if seat.Target != "" {
				t.Fatalf("unmeasured role-less seat acquired a station target = %+v", seat)
			}
			continue
		}
		if seat.Target != "" {
			t.Fatalf("role-less seat acquired a removed Floor target = %+v", seat)
		}
	}
	var text strings.Builder
	writeTeam(&text, m.TeamPage)
	if !strings.Contains(text.String(), "role not declared: omega-unmeasured") {
		t.Fatalf("recorded seat is missing its Role not declared group: %s", text.String())
	}
	m.LaunchSessions = []SessionInfo{{Name: "psi", Agents: []string{"psi-lead"}, Close: &LaunchCloseState{Outcome: "already_closed"}}}
	m.Conversations = []Conversation{{Session: "psi", Handle: "psi-lead", ID: "saved-psi", Source: "launch", State: "ready"}}
	snapshot.fillTeam(&m)
	var resumable *TeamSessionPage
	for i := range m.TeamPage.Sessions {
		if m.TeamPage.Sessions[i].Session == "psi" {
			resumable = &m.TeamPage.Sessions[i]
		}
	}
	if resumable == nil || !resumable.Closed || resumable.ResumeAction == nil || len(resumable.Agents) != 1 || resumable.Agents[0].RoleLabel != "Unknown" {
		t.Fatalf("closed resumable role-less team = %+v", resumable)
	}
	for _, chartTeam := range m.TeamPage.Org.Teams {
		if chartTeam.Session == "psi" {
			t.Fatal("closed resumable role-less team entered the chart")
		}
	}
}

func TestTeamOrgCoordinatorWithoutStationIsUnknown(t *testing.T) {
	m := Model{
		Roster: []RosterSession{{Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "hq", Handle: "hub", Role: "coordinator"}}}}},
		TeamPage: TeamViewPage{recordsPresent: true, Sessions: []TeamSessionPage{{
			Session: "alpha", Conversation: TeamConversation{Coordinator: "hub", CoordinatorStatus: "recorded", CoordinatorCount: 1},
		}}},
	}
	org := buildTeamOrg(m)
	if org == nil || org.Root == nil || org.Root.State != string(StationUnknown) || org.Root.StateWord != "unknown" {
		t.Fatalf("coordinator without station = %+v", org)
	}
}

func TestTeamOrgWaitingWithoutInboxDoesNotOpenFloor(t *testing.T) {
	m := Model{
		Config:   Config{Pages: []string{"team", "floor"}},
		Stations: []Station{{Session: "alpha", Handle: "coder", State: StationWorking}},
		TeamPage: TeamViewPage{recordsPresent: true, Sessions: []TeamSessionPage{{
			Session: "alpha", Agents: []teamAgentFace{{
				Handle: "coder", Role: "coder", State: "working", StateWord: "running",
				Waiting: []TeamOwnerQuestion{{ID: "missing", FromSession: "alpha", By: "coder", Waiting: true}},
			}},
		}}},
	}
	org := buildTeamOrg(m)
	if org == nil || len(org.Teams) != 1 || len(org.Teams[0].Coders) != 1 {
		t.Fatalf("chart = %+v", org)
	}
	node := org.Teams[0].Coders[0]
	if node.State != "waits" || node.Target != "" {
		t.Fatalf("waiting node without its Inbox question = %+v", node)
	}
}

// Review finding: an HTML route rename changed the machine TeamOrg fallback target.
func TestTeamOrgUsesExactRequesterAndInboxLink(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	writeTeamRecordAt(t, root, "beta", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	m := Model{
		BaseRoot: root, GeneratedAt: now, Config: DefaultConfig(), labelKey: testLabelKey,
		Roster: []RosterSession{
			{Session: "base", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "base", Handle: "coord-a", Role: "coordinator", Model: "opus"}}}},
			{Session: "alpha", Agents: []RosterAgent{
				{RosterEntry: RosterEntry{Session: "alpha", Handle: "guide-a", Role: "lead"}},
				{RosterEntry: RosterEntry{Session: "alpha", Handle: "worker-a", Role: "coder"}},
			}},
			{Session: "beta", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "beta", Handle: "guide-a", Role: "lead"}}}},
		},
		Stations: []Station{
			{Session: "base", Handle: "coord-a", State: StationWorking},
			{Session: "alpha", Handle: "worker-a", State: StationWorking},
		},
		Asks: []Ask{
			{Key: "/base#q25", Kind: "question", Human: true, From: Participant{Session: "base", Handle: "coord-a"}, Opened: now},
			{Key: "qa", Kind: "question", Human: true, From: Participant{Session: "alpha", Handle: "worker-a"}, Opened: now},
		},
	}
	m.Inbox.Items = append(m.Inbox.Items, OwnerItem{ID: "qa", Kind: "question"})
	for i := 0; i <= viewLimit; i++ {
		id := "q" + strconv.Itoa(i)
		if i == viewLimit {
			id = "/base#q25"
		}
		m.Inbox.Items = append(m.Inbox.Items, OwnerItem{ID: id, Kind: "question"})
	}
	snapshot := Snapshot{BaseRoot: root, Messages: map[string]Message{
		"/base#q25": {Key: "/base#q25", ID: "q25", Session: "base", From: "coord-a", Kind: "question"},
		"qa":        {Key: "qa", ID: "qa", Session: "alpha", From: "worker-a", Kind: "question"},
	}}
	snapshot.fillTeam(&m)
	org := m.TeamPage.Org
	if org == nil || org.Root == nil || org.Root.WaitingCount != 1 || org.Root.Target != "view-inbox" {
		t.Fatalf("root question or bounded Inbox link = %+v", org)
	}
	var html strings.Builder
	if err := WriteHTML(&html, m, ""); err != nil {
		t.Fatal(err)
	}
	// Review finding: PR #2767 review found that Teams Open Inbox used the machine view ID as an HTML fragment.
	if !strings.Contains(html.String(), `href="#inbox">Open Inbox</a>`) || !strings.Contains(html.String(), `"html_target":"inbox"`) || strings.Contains(html.String(), `href="#view-inbox"`) {
		t.Fatal("Teams Open Inbox lacks the rendered and JSON HTML targets")
	}
	for _, team := range m.TeamPage.Sessions {
		if team.Session == "beta" && team.Conversation.WaitingForOwner {
			t.Fatal("another team's wait leaked into beta")
		}
		for _, agent := range team.Agents {
			want := team.Session == "alpha" && agent.Handle == "worker-a"
			if want && (len(agent.Waiting) != 1 || agent.Waiting[0].ID != "qa") {
				t.Fatalf("same-named coder question = %+v", agent)
			}
			if !want && agent.Waiting != nil {
				t.Fatalf("question leaked to %s/%s", team.Session, agent.Handle)
			}
		}
	}
	if len(org.Teams) != 2 || len(org.Teams[0].Coders) != 1 {
		t.Fatalf("same-named team seat = %+v", org.Teams)
	}
	coder := org.Teams[0].Coders[0]
	if coder.WaitingCount != 1 || coder.Target != inboxAnchor("qa") {
		t.Fatalf("same-named coder chart target = %+v", coder)
	}
}

func TestTeamOrgWaitingSurvivesQuestionHistoryWindow(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	m := Model{BaseRoot: root, GeneratedAt: now, Config: DefaultConfig(), Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{{
		RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-a", Role: "coder"},
	}}}}}
	m.Asks = []Ask{
		{Key: "/base#old-open", Kind: "question", Human: true, Subject: "Old unresolved question", Opened: now.Add(-time.Hour),
			From: Participant{Session: "alpha", Handle: "coder-a"}},
		{Key: "old-discuss", Kind: "question", Human: true, Subject: "Old discussion", Opened: now.Add(-2 * time.Hour), Ruling: true,
			From: Participant{Session: "alpha", Handle: "coder-a"}},
	}
	m.Inbox.Items = []OwnerItem{{ID: "/base#old-open", Kind: "question", Title: "Old unresolved question"}}
	snapshot := Snapshot{BaseRoot: root, Messages: map[string]Message{
		"/base#old-open": {Key: "/base#old-open", ID: "old-open", Session: "alpha", From: "coder-a", Kind: "question", Subject: "Old unresolved question", Created: now.Add(-time.Hour).Format(time.RFC3339)},
		"old-discuss":    {Key: "old-discuss", ID: "old-discuss", Session: "alpha", From: "coder-a", Kind: "question", Subject: "Old discussion", Created: now.Add(-2 * time.Hour).Format(time.RFC3339)},
		"discuss-reply":  {Key: "discuss-reply", ID: "discuss-reply", Session: "alpha", From: "user", Kind: "status", Refs: []string{"old-discuss"}, Labels: []string{"discuss"}, Created: now.Add(-90 * time.Minute).Format(time.RFC3339)},
	}}
	for i := 0; i < teamThreadMessages; i++ {
		key := "answered-" + strconv.Itoa(i)
		created := now.Add(time.Duration(i) * time.Minute)
		m.Asks = append(m.Asks, Ask{Key: key, Kind: "question", Human: true, Subject: "Newer answered question", Opened: created, OwnerReplied: true,
			From: Participant{Session: "alpha", Handle: "coder-a"}})
		snapshot.Messages[key] = Message{Key: key, ID: key, Session: "alpha", From: "coder-a", Kind: "question", Subject: "Newer answered question", Created: created.Format(time.RFC3339)}
	}
	snapshot.fillTeam(&m)
	conversation := m.TeamPage.Sessions[0].Conversation
	if !conversation.WaitingForOwner || !conversation.QuestionsCut || len(conversation.Questions) != teamThreadMessages {
		t.Fatalf("question projection lost its unclipped wait or clipped history: %+v", conversation)
	}
	org := m.TeamPage.Org
	if org == nil || len(org.Teams) != 1 || len(org.Teams[0].Coders) != 1 {
		t.Fatalf("chart team = %+v", org)
	}
	coder := org.Teams[0].Coders[0]
	if coder.WaitingCount != 2 || coder.State != "waits" || coder.Target != inboxAnchor("/base#old-open") {
		t.Fatalf("chart dropped the older unresolved wait: %+v", coder)
	}
}

func TestTeamOrgMarksQuestionsNotFullyRead(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	m := Model{
		BaseRoot: root, Config: DefaultConfig(),
		Sources: []SourceView{{Name: "amq", Status: StatusDegraded, Detail: "one home could not be read"}},
		Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{{
			RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-a", Role: "coder"},
		}}}},
	}
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	if m.TeamPage.Org == nil || m.TeamPage.Org.QuestionNote != "Questions could not be fully read." {
		t.Fatalf("degraded question source is missing from the chart: %+v", m.TeamPage.Org)
	}
}

func TestTeamOrgAbsentWithoutRecordsAndSupportsLargeFleet(t *testing.T) {
	root := t.TempDir()
	m := Model{BaseRoot: root, Config: DefaultConfig(), Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{{
		RosterEntry: RosterEntry{Session: "alpha", Handle: "lead", Role: "lead"},
	}}}}}
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	if m.TeamPage.Org != nil {
		t.Fatal("roster-only team created a chart without a team record")
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	teamStart := strings.Index(html, `<section class="view view-team"`)
	if teamStart < 0 {
		t.Fatal("Team section is absent")
	}
	teamEnd := strings.Index(html[teamStart:], "</section>")
	if teamEnd < 0 || strings.Contains(html[teamStart:teamStart+teamEnd], "data-team-org") {
		t.Fatal("zero-record Team section gained chart markup")
	}
	const modelOpen = `<script type="application/json" id="model">`
	modelStart := strings.Index(html, modelOpen)
	if modelStart < 0 {
		t.Fatal("embedded model is absent")
	}
	modelEnd := strings.Index(html[modelStart+len(modelOpen):], "</script>")
	if modelEnd < 0 || strings.Contains(html[modelStart+len(modelOpen):modelStart+len(modelOpen)+modelEnd], `"team_org"`) {
		t.Fatal("zero-record page gained chart model data")
	}
	large := Model{TeamPage: TeamViewPage{recordsPresent: true}}
	for team := 0; team < 6; team++ {
		session := TeamSessionPage{Session: "team-" + strconv.Itoa(team), Conversation: TeamConversation{CoordinatorStatus: "missing"}}
		for coder := 0; coder < 20; coder++ {
			session.Agents = append(session.Agents, teamAgentFace{Handle: "coder-" + strconv.Itoa(coder), Role: "coder", State: "working"})
		}
		large.TeamPage.Sessions = append(large.TeamPage.Sessions, session)
	}
	large.TeamPage.Sessions = append(large.TeamPage.Sessions, TeamSessionPage{
		Session: "closed-resumable", Closed: true,
		sessionLaunchView: sessionLaunchView{ResumeAction: &pageSessionAction{Enabled: true}},
		Agents:            []teamAgentFace{{Handle: "coder", Role: "coder", State: "off"}},
	})
	org := buildTeamOrg(large)
	if org == nil || len(org.Teams) != 6 {
		t.Fatalf("large fleet teams = %+v", org)
	}
	for _, team := range org.Teams {
		if len(team.Coders) != 20 {
			t.Fatalf("large fleet team %s has %d coders", team.Session, len(team.Coders))
		}
	}
}

func TestTeamOrgDOMKeepsOneKeyboardTreeAndCompactCSS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to exercise the chart DOM")
	}
	js, err := os.ReadFile("web/team_org.js")
	if err != nil {
		t.Fatal(err)
	}
	source := string(js)
	template, err := os.ReadFile("web/views/team.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, mount := range []string{`<p class="team-org-summary" data-team-org-summary></p>`, `<div class="team-org-legend" data-team-org-legend></div>`} {
		if !strings.Contains(string(template), mount) {
			t.Fatalf("chart template lacks mount %q", mount)
		}
	}
	css, err := os.ReadFile("web/team_org.css")
	if err != nil {
		t.Fatal(err)
	}
	compact := string(css)
	teamCSS, err := os.ReadFile("web/team.css")
	if err != nil {
		t.Fatal(err)
	}
	waitSelector := ".team-org-node.station-waits .team-org-state"
	selectorAt := strings.Index(string(teamCSS), waitSelector)
	if selectorAt < 0 {
		t.Fatal("Team wait pill selector is absent")
	}
	waitPillRule := string(teamCSS)[selectorAt:]
	waitPillRule = waitPillRule[:strings.Index(waitPillRule, "}")]
	if !strings.Contains(waitPillRule, "color: var(--amber-ink)") || !strings.Contains(waitPillRule, "background: var(--amber-wash)") {
		t.Fatal("Team wait pill lost its readable amber-on-wash rule")
	}
	media := strings.Index(compact, "@media (max-width: 600px)")
	if media < 0 || !strings.Contains(compact[media:], ".team-org-team > ul { flex-direction: column;") ||
		!strings.Contains(compact[media:], ".team-org-leads, .team-org-consultants { flex: 0 0 auto;") ||
		!strings.Contains(compact[media:], ".team-org-team::before { top: -28px; bottom: -28px; height: auto;") ||
		!strings.Contains(compact[media:], ".team-org-team:last-child::before { bottom: auto; height: 44px;") ||
		!strings.Contains(compact, ".team-org-name { display: block; padding-left: 16px;") ||
		!strings.Contains(compact, ".team-org-team > .read-error { padding-left: 16px;") ||
		!strings.Contains(compact, ".team-org-tree { display: flex; flex-wrap: wrap; align-items: stretch;") ||
		!strings.Contains(compact, ".team-org-team::before { top: -28px; bottom: 0;") {
		t.Fatal("390 px CSS does not keep one stacked lead and consultant tree with a joined trunk")
	}
	for _, forbidden := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "setAttribute(\"style\"", "setAttribute('style'", "style=", "createElementNS", "matchMedia", "innerWidth", "fetch(", "setInterval", "setTimeout"} {
		if strings.Contains(source, forbidden) {
			t.Fatalf("chart script contains forbidden %q", forbidden)
		}
	}
	if regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`).MatchString(compact) {
		t.Fatal("chart CSS introduces a fixed color")
	}
	containerRule := compact[:strings.Index(compact, "}")]
	if strings.Contains(containerRule, "background") {
		t.Fatal("chart wires need the page background, not a card background")
	}
	stateRule := compact[strings.Index(compact, ".team-org-state {"):]
	stateRule = stateRule[:strings.Index(stateRule, "}")]
	if !strings.Contains(stateRule, "background: var(--tint)") || !strings.Contains(stateRule, "color: var(--muted)") {
		t.Fatal("chart state pill lost its neutral readable base")
	}
	waitRules := compact[strings.Index(compact, "/* Wait wires"):media]
	if !strings.Contains(waitRules, "border-color: var(--wait)") {
		t.Fatal("chart wait wires lost their wait tone")
	}
	for _, forbidden := range []string{
		`.team-org[data-team-org-waits="true"] .team-org-root::before`,
		`.team-org-tree li li[data-team-org-waits="true"]::after`,
		`.team-org-tree li li[data-team-org-path="true"]::after`,
	} {
		if strings.Contains(compact, forbidden) {
			t.Fatalf("chart wait wire overshoots its path with %q", forbidden)
		}
	}
	harness := `
const vm = require("vm");
function element(tag) {
  return {tag:tag, className:"", attrs:{}, children:[], _text:"",
    set textContent(value) { this._text = String(value); this.children = []; },
    get textContent() { return this._text + this.children.map(text).join(""); },
    setAttribute(name, value) { this.attrs[name] = String(value); },
    getAttribute(name) { return this.attrs[name]; },
    removeAttribute(name) { delete this.attrs[name]; },
    append(...nodes) { nodes.forEach(node => { if (node.tag) node.parent = this; }); this.children.push(...nodes); }
  };
}
function text(node) { return node.nodeType === 3 ? node.value : node.textContent; }
function walk(node, visit) { visit(node); (node.children || []).forEach(child => { if (child.tag) walk(child, visit); }); }
function shape(node) { return {tag:node.tag, attrs:node.attrs, children:node.children.filter(child => child.tag).map(shape)}; }
const tree = element("ul");
const container = element("section");
const summary = element("p");
const legend = element("div");
const view = {querySelector(selector) {
  if (selector === "[data-team-org-tree]") return tree;
  if (selector === ".team-org") return container;
  if (selector === "[data-team-org-summary]") return summary;
  if (selector === "[data-team-org-legend]") return legend;
  return null;
}};
const model = {root:{session:"alpha",handle:"coord",model:"opus",state:"working",state_word:"running",waiting_count:0,target:"station-coord",html_target:"station-coord"}, teams:[{session:"alpha", name:"alpha",
  leads:[{session:"alpha",handle:"lead",model:"pi",state:"quiet",state_word:"idle",waiting_count:0}],
  consultants:[{session:"alpha",handle:"consultant",model:"gpt",state:"waits",state_word:"waits for you",waiting_count:2,target:"view-inbox",html_target:"inbox"}],
  coders:Array.from({length:20}, (_,i) => ({session:"alpha",handle:"coder-"+i,model:"pi",state:"working",state_word:"running",waiting_count:0}))}]};
const encoded = {textContent:JSON.stringify({team_org:model})};
const context = {window:{}, document:{createElement:element, createTextNode(value) { return {nodeType:3,value:String(value)}; }, getElementById(id) { return id === "model" ? encoded : null; }}};
vm.createContext(context);
vm.runInContext(SCRIPT, context);
context.window.amqRenderTeamOrg(view, "alpha");
const first = JSON.stringify(shape(tree));
context.window.amqRenderTeamOrg(view, "alpha");
if (JSON.stringify(shape(tree)) !== first) throw new Error("refresh duplicated or changed the tree");
let teams = 0, lists = 0, nodes = [], links = [];
walk(tree, node => {
  if (node.attrs["data-team-org-session"] !== undefined) teams++;
  if (node.tag === "ul") lists++;
  if (node.attrs["data-team-org-node"] !== undefined) nodes.push(node);
  if (node.tag === "a") links.push(node);
});
if (teams !== 1 || nodes.length !== 23 || links.length !== 2) throw new Error("wrong tree, nodes, or links: " + teams + "/" + nodes.length + "/" + links.length);
if (links.map(node => node.attrs["data-handle"]).join(",") !== "coord,consultant") throw new Error("wrong keyboard link order");
if (links[1].attrs.href !== "#inbox") throw new Error("rendered Team target did not use html_target: " + links[1].attrs.href);
if (links.some(node => node.attrs.tabindex !== undefined)) throw new Error("native Tab order was replaced");
if (nodes.filter(node => node.tag !== "a" && node.tag !== "span").length) throw new Error("non-native seat element");
if (text(tree).indexOf("consultant · gpt — waits for you — 2 questions") < 0) throw new Error("seat line is incomplete");
if (tree.children.length !== 2 || lists < 4) throw new Error("chart is not one coordinator and team tree");
if (summary.textContent !== "23 agents in 1 team. 2 questions wait for you, 21 running.") throw new Error("wrong summary: " + summary.textContent);
if (text(legend) !== "runningidlewaits for youpath to who waits for you") throw new Error("legend is not the model vocabulary: " + text(legend));
if (container.attrs["data-team-org-waits"] !== "true") throw new Error("waiting root path is not marked");
let waitMarks = 0, pathMarks = 0;
walk(tree, node => {
  if (node.attrs["data-team-org-waits"] === "true") waitMarks++;
  if (node.attrs["data-team-org-path"] === "true") pathMarks++;
});
if (waitMarks !== 3 || pathMarks !== 1) throw new Error("wrong wait path marks: " + waitMarks + "/" + pathMarks);
model.teams.push({session:"beta", name:"beta", coders:[{session:"beta",handle:"beta-1",model:"pi",state:"working",state_word:"running",waiting_count:0}]});
encoded.textContent = JSON.stringify({team_org:model});
context.window.amqRenderTeamOrg(view, "alpha");
let selectedTeams = [], teamNodes = [];
walk(tree, node => { if (node.attrs["data-team-org-session"] !== undefined) { selectedTeams.push(node.attrs["data-team-org-session"]); teamNodes.push(node); } });
if (selectedTeams.join(",") !== "alpha,beta") throw new Error("valid team did not render the full chart: " + selectedTeams);
if (teamNodes[1].attrs["data-team-org-waits"] || teamNodes[1].attrs["data-team-org-path"]) throw new Error("team without a wait joined the wait path");
if (summary.textContent !== "24 agents in 2 teams. 2 questions wait for you, 22 running.") throw new Error("summary did not follow the model: " + summary.textContent);
model.teams.push({session:"gamma", name:"gamma", record_read_error:"read failed"});
encoded.textContent = JSON.stringify({team_org:model});
context.window.amqRenderTeamOrg(view, "alpha");
if (summary.textContent !== "24 agents in 3 teams. 2 questions wait for you in readable teams, 22 running. 1 team unreadable; its questions are not counted.") throw new Error("unreadable team is missing from the summary: " + summary.textContent);
model.teams[0].coders[10].state = "waits";
model.teams[0].coders[10].state_word = "waits for you";
model.teams[0].coders[10].waiting_count = 1;
encoded.textContent = JSON.stringify({team_org:model});
context.window.amqRenderTeamOrg(view, "alpha");
let beforeWait, atWait, afterWait;
walk(tree, node => {
  if (node.attrs["data-handle"] === "coder-9") beforeWait = node.parent;
  if (node.attrs["data-handle"] === "coder-10") atWait = node.parent;
  if (node.attrs["data-handle"] === "coder-11") afterWait = node.parent;
});
if (beforeWait.attrs["data-team-org-path"] !== "true" || atWait.attrs["data-team-org-waits"] !== "true" || afterWait.attrs["data-team-org-path"]) throw new Error("middle coder wait path has the wrong bounds");
if (summary.textContent !== "24 agents in 3 teams. 3 questions wait for you in readable teams, 21 running. 1 team unreadable; its questions are not counted.") throw new Error("middle wait summary is wrong: " + summary.textContent);
model.teams[0].coders[10].state = "working";
model.teams[0].coders[10].state_word = "running";
model.teams[0].coders[10].waiting_count = 0;
encoded.textContent = JSON.stringify({team_org:model});
context.window.amqRenderTeamOrg(view, "alpha");
const full = JSON.stringify(shape(tree));
context.window.amqRenderTeamOrg(view, null);
if (!container.hidden || tree.children.length !== 0 || text(tree) !== "") throw new Error("missing team retained chart content");
context.window.amqRenderTeamOrg(view, "alpha");
if (container.hidden || JSON.stringify(shape(tree)) !== full) throw new Error("valid team did not restore the full chart");
context.window.amqRenderTeamOrg(view, "");
if (container.hidden || JSON.stringify(shape(tree)) !== full) throw new Error("base-root team hid the chart");
context.window.amqRenderTeamOrg(view, "base");
if (container.hidden || JSON.stringify(shape(tree)) !== full) throw new Error("open team named base hid the chart");
context.window.amqRenderTeamOrg(view, "delta");
if (container.hidden || JSON.stringify(shape(tree)) !== full) throw new Error("closed resumable team produced an empty chart");
model.teams[1].leads = [{session:"beta",handle:"lead",model:"pi",state:"quiet",state_word:"idle",waiting_count:0}];
encoded.textContent = JSON.stringify({team_org:model});
context.window.amqRenderTeamOrg(view, "alpha");
if (summary.textContent !== "25 agents in 3 teams. 2 questions wait for you in readable teams, 22 running. 1 team unreadable; its questions are not counted.") throw new Error("same handle in another session was deduplicated: " + summary.textContent);
model.teams[0].others = [model.root];
encoded.textContent = JSON.stringify({team_org:model});
context.window.amqRenderTeamOrg(view, "alpha");
if (summary.textContent !== "25 agents in 3 teams. 2 questions wait for you in readable teams, 22 running. 1 team unreadable; its questions are not counted.") throw new Error("duplicate seat was counted twice: " + summary.textContent);
model.teams[0].consultants[0].state = "quiet";
model.teams[0].consultants[0].state_word = "idle";
model.teams[0].consultants[0].waiting_count = 0;
encoded.textContent = JSON.stringify({team_org:model});
context.window.amqRenderTeamOrg(view, "alpha");
waitMarks = 0;
pathMarks = 0;
walk(tree, node => {
  if (node.attrs["data-team-org-waits"] === "true") waitMarks++;
  if (node.attrs["data-team-org-path"] === "true") pathMarks++;
});
if (container.attrs["data-team-org-waits"] || waitMarks || pathMarks) throw new Error("answered wait left a marked path");
if (text(legend).indexOf("path to who waits for you") >= 0) throw new Error("answered wait left its legend entry");
if (summary.textContent !== "25 agents in 3 teams. 0 questions wait for you in readable teams, 22 running. 1 team unreadable; its questions are not counted.") throw new Error("answered wait summary is wrong: " + summary.textContent);
model.teams[0].others = [];
model.root.waiting_count = 1;
encoded.textContent = JSON.stringify({team_org:model});
context.window.amqRenderTeamOrg(view, "alpha");
if (container.attrs["data-team-org-waits"]) throw new Error("coordinator-only wait marked a team path");
model.root.waiting_count = 0;
model.teams = model.teams.filter(face => face.session !== "gamma");
model.question_note = "Questions could not be fully read.";
encoded.textContent = JSON.stringify({team_org:model});
context.window.amqRenderTeamOrg(view, "alpha");
if (summary.textContent !== "25 agents in 2 teams. at least 0 questions wait for you, 22 running. Questions could not be fully read.") throw new Error("partial question coverage is not explicit: " + summary.textContent);
`
	harness = strings.Replace(harness, "SCRIPT", strconv.Quote(source), 1)
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(harness)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("chart DOM: %v\n%s", err, out)
	}
}
