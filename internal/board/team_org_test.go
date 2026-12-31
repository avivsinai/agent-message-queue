package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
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
	if got := strings.Count(html, `role="group" aria-label="Team chart"`); got != 1 {
		t.Fatalf("chart frame count = %d", got)
	}
	if got := strings.Count(html, `<button type="button" class="org-node `); got != 5 {
		t.Fatalf("chart node count = %d, want lead + two consultants + two coders", got)
	}
	if got := strings.Count(html, `<button type="button" class="lead-card s-waits"`); got != 1 {
		t.Fatalf("coordinator card count = %d, want one waiting card above all teams", got)
	}
	if got := strings.Count(html, `<aside class="org-detail" id="org-detail-`); got != 6 {
		t.Fatalf("details panel count = %d, want one for each of the six seats", got)
	}
	// The closed team's lead is on no open team: the List gives it its own
	// side panel, not a chart panel.
	if got := strings.Count(html, `data-org-detail="`); got != 7 || !strings.Contains(html, `data-org-detail="beta/beta-lead"`) {
		t.Fatalf("side panel count = %d, want the six chart seats and the seat on no team", got)
	}
	for _, want := range []string{
		`data-team-org-session="alpha"`, `data-team-org-session="broken"`, `data-team-session="alpha"`,
		"alpha-coordinator", "alpha-consultant-1", "alpha-consultant-2", "1 question waits for you",
		"record unreadable; hierarchy unavailable.", "data-team-org-error>", "data-team-org-legend", `href="#` + inboxAnchor("q1") + `"`,
		`<p class="org-summary" data-team-org-summary>7 agents: 6 in 2 teams, 1 not on a team. 2 wait for you`, `<span class="pill-dot" aria-hidden="true"></span>2 wait for you</button>`,
		`<span class="root-stub hot" aria-hidden="true"></span>`, `class="bar-mid hot-top hot"`,
		".org-frame { position: relative;", ".bar-half.hot, .bar-mid.hot-top { border-top-color: var(--wait); }", ".wire-up.hot-up, .wire-down.hot", "@media (max-width: 860px)",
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

	// A team whose only wait is one review: the page says it waits, as the
	// Inbox does. The team JSON and text count questions only, so they are
	// the same as with no review at all.
	m.Asks, m.Inbox.Items, snapshot.Messages = nil, nil, map[string]Message{}
	snapshot.fillTeam(&m)
	quietJSON, err := json.Marshal(teamViewFields(m))
	if err != nil {
		t.Fatal(err)
	}
	text.Reset()
	writeTeam(&text, m.TeamPage)
	quietText := text.String()
	m.Asks = []Ask{{Key: "r1", Kind: format.KindReviewRequest, Human: true, Subject: "Review the retry change", Opened: now.Add(-time.Minute),
		From: Participant{Session: "alpha", Handle: "alpha-1"}, Owner: Participant{Handle: "user"}}}
	m.Inbox.Items = []OwnerItem{{ID: "r1", Kind: format.KindReviewRequest, Title: "Review the retry change"}}
	snapshot.Messages = map[string]Message{"r1": {Key: "r1", ID: "r1", Session: "alpha", From: "alpha-1", Kind: format.KindReviewRequest, Subject: "Review the retry change"}}
	snapshot.fillTeam(&m)
	reviewJSON, err := json.Marshal(teamViewFields(m))
	if err != nil {
		t.Fatal(err)
	}
	if string(reviewJSON) != string(quietJSON) {
		t.Errorf("a waiting review changed the team JSON:\n%s\n%s", quietJSON, reviewJSON)
	}
	text.Reset()
	writeTeam(&text, m.TeamPage)
	if text.String() != quietText {
		t.Errorf("a waiting review changed the team text:\n%s", text.String())
	}
	page.Reset()
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	html = page.String()
	for _, want := range []string{
		`<p class="org-summary" data-team-org-summary>7 agents: 6 in 2 teams, 1 not on a team. 1 waits for you`, `<span class="pill-dot" aria-hidden="true"></span>alpha-1 waits for you</button>`,
		`<div class="ask-head">1 review waits for you</div><ul class="ask-list"><li>Review the retry change</li></ul><a class="ask-link" href="#` + inboxAnchor("r1") + `">Answer in Inbox</a>`,
		`<span class="org-ask">Review the retry change</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page with one waiting review lacks %q", want)
		}
	}
	if strings.Contains(html, "No one waits for you") {
		t.Error("the page says no one waits while a review waits")
	}
	seat := html[strings.Index(html, `data-team-agent="alpha-1"`):]
	seat = seat[:strings.Index(seat[1:], `data-team-agent="`)+1]
	if !regexp.MustCompile(`<h1 id="heading-team/alpha">[^<]*</h1><span class="org-chip s-waits">`).MatchString(html) || !strings.Contains(seat, `<span class="org-chip s-waits">`) {
		t.Error("the team page head or the seat row does not say the team waits")
	}
}

// Review finding: user report on the v0.288.0 board: a chart card said "model not recorded" while Details showed the seat's observed model.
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
	hub := TeamOrgNode{Handle: "hub"}.DOMID()
	card := `<button type="button" class="lead-card s-running" id="org-node-` + hub + `" data-org-open="/hub" aria-expanded="false" aria-controls="org-detail-` + hub + `">`
	if !strings.Contains(html, card+`<span class="lead-mark" aria-hidden="true">C</span><span class="lead-body"><span class="lead-title"><span class="lead-name">hub</span>`) ||
		!strings.Contains(html, `<span class="lead-note">Opus</span>`) {
		t.Fatal("server-rendered coordinator card is missing its handle or model")
	}
	if !strings.Contains(html, `<aside class="org-detail" id="org-detail-`+hub+`" aria-label="Agent details" data-team-detail data-org-detail="/hub" hidden>`) ||
		!strings.Contains(html, `<div class="detail-kicker">Head of the fleet</div><h2 class="detail-name">hub</h2>`) ||
		!strings.Contains(html, `<span class="detail-key">Talks to</span><span class="detail-value">You, and 2 team leads</span>`) {
		t.Fatal("server-rendered coordinator details are missing")
	}
	// No Floor link remains, and a coordinator with no question has no ask box.
	if strings.Contains(html, "Open Floor") || strings.Contains(html, "Answer in Inbox") {
		t.Fatal("coordinator Floor target or empty ask box is shown")
	}
	if !strings.Contains(html, `<p class="org-warn">Questions could not be fully read. At least the questions shown wait for you.</p>`) {
		t.Fatal("partial coordinator question coverage lost the at-least qualifier")
	}
	// Every chart button opens a details panel that the server rendered.
	opens := regexp.MustCompile(`data-org-open="([^"]*)"`).FindAllStringSubmatch(html, -1)
	if len(opens) < 3 {
		t.Fatalf("chart buttons = %d, want the coordinator and two team leads", len(opens))
	}
	for _, open := range opens {
		if !strings.Contains(html, `data-org-detail="`+open[1]+`"`) {
			t.Fatalf("chart button %q opens no details panel", open[1])
		}
	}
	org.Root.WaitingCount = 1
	org.Root.questions = []TeamOwnerQuestion{{ID: "q1", Title: "Which path?", Waiting: true}}
	org.Root.Target = inboxAnchor("q1")
	org.Root.HTMLTarget = org.Root.Target
	org.Root.pageTarget = org.Root.HTMLTarget
	inboxLink := `<a class="ask-link" href="#` + org.Root.Target + `">Answer in Inbox</a>`
	page.Reset()
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), inboxLink) || !strings.Contains(page.String(), `<div class="ask-head">1 question waits for you</div>`) || strings.Contains(page.String(), "Open Floor") {
		t.Fatal("coordinator waiting target is missing or labelled Floor")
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
	start := strings.Index(html, `data-team-org-body>`)
	if start < 0 {
		t.Fatal("chart section is missing")
	}
	end := strings.Index(html[start:], `data-team-missing`)
	if end < 0 {
		t.Fatal("chart section is missing")
	}
	chart := html[start : start+end]
	if !strings.Contains(chart, `<span class="detail-key">Prompt</span><span class="detail-value">prompt state not reported</span>`) || strings.Contains(chart, "no prompt") {
		t.Fatalf("unmeasured prompt text is untruthful or missing")
	}
	if !strings.Contains(chart, `<span class="team-name">alpha</span><span class="node-handle">`) || strings.Count(chart, `<span class="team-name">alpha</span>`) != 1 {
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
	for _, want := range []string{
		`<div class="org-node s-unknown"><span class="team-name">two-leads</span><span class="node-role">2 team leads: ambiguous</span></div>`,
		`<div class="org-node s-unknown"><span class="team-name">one-lead-ambiguous</span><span class="node-role">2 team leads: ambiguous</span></div>`,
		`<span class="node-handle" title="lead-a">lead-a</span><span class="coder-model">team lead</span>`,
		`<span class="node-handle" title="lead-c">lead-c</span><span class="coder-model">team lead</span>`,
		`<div class="org-node s-unknown"><span class="team-name">empty</span><span class="node-role">no team lead recorded</span></div>`,
		`<p class="no-coders">No seats yet.</p>`,
	} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("chart lacks %q", want)
		}
	}
	if strings.Contains(page.String(), `<span class="team-name">two-leads</span><span class="node-handle">`) {
		t.Error("an ambiguous team names one lead card as its team lead")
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
	for _, want := range []string{`data-team-org-session="broken"`, `data-team-org-session="empty"`, "data-team-org-error>", "No seats yet.", "no team lead recorded"} {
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
	if !strings.Contains(html.String(), `<a class="ask-link" href="#inbox">Answer in Inbox</a>`) || strings.Contains(html.String(), `href="#view-inbox"`) {
		t.Fatal("Teams Answer in Inbox lacks its HTML target")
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
	team := html[teamStart : teamStart+max(teamEnd, 0)]
	if teamEnd < 0 || strings.Contains(team, "data-team-org-frame") || strings.Contains(team, "data-org-open") || strings.Contains(team, "data-org-detail") {
		t.Fatal("zero-record Team section gained chart markup")
	}
	// An open team with no chart is one plain line that links its team
	// page: no "No teams yet", no button, no command, no summary, no pill,
	// no seat dump from the roster.
	if !strings.Contains(team, `<p class="org-empty" data-team-no-chart>No chart yet: <a href="#team%2falpha">alpha</a></p>`) || !strings.Contains(team, `id="team/alpha"`) {
		t.Fatal("zero-record Team section does not list the open team without a chart")
	}
	if strings.Contains(team, "No teams yet") || strings.Contains(team, "No open teams") || strings.Contains(team, "waits for you") || strings.Contains(team, "data-team-org-summary") {
		t.Fatalf("zero-record Team section says there is no team: %s", team)
	}
	for _, dump := range []string{"Seat usage", "Recent presence", "without recent presence", "Session details"} {
		if strings.Contains(team, dump) {
			t.Fatalf("zero-record Team section shows the seat dump %q", dump)
		}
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

// Teams says "No teams yet" only when no open team exists. An open team
// that has no chart, next to a team that has one, is named under the chart.
func TestTeamsNamesOpenTeamsWithoutAChart(t *testing.T) {
	teamsHTML := func(t *testing.T, root string, roster []RosterSession, stations ...Station) string {
		t.Helper()
		m := Model{BaseRoot: root, Config: DefaultConfig(), Roster: roster, Stations: stations}
		(Snapshot{BaseRoot: root}).fillTeam(&m)
		var page strings.Builder
		if err := WriteHTML(&page, m, ""); err != nil {
			t.Fatal(err)
		}
		return viewHTML(t, withoutEmbeddedAssets(page.String()), `<section class="view view-team"`)
	}
	t.Run("no team", func(t *testing.T) {
		teams := teamsHTML(t, t.TempDir(), nil)
		if !strings.Contains(teams, `data-team-org-empty>No teams yet. Ask the coordinator to set one up. To start a team yourself, run the command in the repository. <button type="button" class="btn small copy" data-command="amq team new"`) || strings.Contains(teams, "No chart yet") {
			t.Fatalf("Teams without any team = %s", teams)
		}
	})
	t.Run("chart team and a team without a chart", func(t *testing.T) {
		root := t.TempDir()
		writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
		teams := teamsHTML(t, root, []RosterSession{
			{Session: "alpha", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-lead", Role: "lead", ValidHandle: true}}}},
			{Session: "solo", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "solo", Handle: "solo-lead", Role: "lead", ValidHandle: true}}}},
		}, Station{Session: "solo", Handle: "solo-lead", State: StationQuiet})
		if !strings.Contains(teams, "data-team-org-frame") || !strings.Contains(teams, `<p class="org-empty" data-team-no-chart>No chart yet: <a href="#team%2fsolo">solo</a></p>`) {
			t.Fatalf("Teams does not name the open team without a chart under the chart: %s", teams)
		}
		if strings.Contains(teams, "No teams yet") || strings.Contains(teams, "No open teams") || strings.Contains(teams, "No chart yet: <a href=\"#team%2falpha\"") {
			t.Fatalf("Teams with a chart team says there is no team: %s", teams)
		}
		// Review finding: the menu and this line named the team, and the
		// List said "Not on a team" for its agent and the summary left the
		// team out of its count.
		row := sourceBlock(t, teams, `data-org-open="solo/solo-lead"`, "</tr>")
		if !strings.Contains(teams, `data-team-org-summary>2 agents in 2 teams. `) || !strings.Contains(row, `<td data-label="Team"><a href="#team%2fsolo">solo</a></td>`) || strings.Contains(teams, "Not on a team") {
			t.Fatalf("the List and the summary do not count the team without a chart as a team: %s", row)
		}
	})
}

// Chart node ids never collide: a-b/c and a/b-c get different ids, so
// aria-controls names the right details panel.
func TestTeamOrgNodeIDsDoNotCollide(t *testing.T) {
	if (TeamOrgNode{Session: "a-b", Handle: "c"}).DOMID() == (TeamOrgNode{Session: "a", Handle: "b-c"}).DOMID() {
		t.Fatal("ambiguous session/handle pairs share an org node id")
	}
}

// The chart details panel names a seat's unread mail, the open requests it
// owes, a reached usage limit and its latest prompt size, in plain words.
// The JSON chart keeps its fields.
func TestTeamOrgDetailsNameSeatMailOwesLimitAndContext(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	request, _ := Obligation("alpha/coder/request")
	amq := Result{
		Status: StatusOK, ObservedAt: now,
		AMQ: &AMQContext{BaseRoot: root, Sessions: []SessionInfo{{Name: "alpha", Path: filepath.Join(root, "alpha")}}},
		Roster: []RosterEntry{
			{Session: "alpha", Handle: "alpha-lead", Role: "lead", ValidHandle: true, Counted: true},
			{Session: "alpha", Handle: "coder", Role: "coder", ValidHandle: true, Counted: true,
				UnreadCount: 3, EligibleCount: 2, PassiveCount: 1, OldestEligibleUnreadAt: now.Add(-5 * time.Minute)},
		},
		Items: []Item{{
			Ref: request, Title: "Fix the login redirect", State: StateActive, Structural: true,
			Owner:      Owner{Kind: OwnerAgent, Session: "alpha", Handle: "coder"},
			Reason:     Reason{Since: now.Add(-time.Hour)},
			Obligation: &ObligationFacts{OpenerID: "request", OwnerSession: "alpha", CompletionKind: "answer"},
		}},
	}
	m := Build(Input{Results: []NamedResult{{Name: "amq", Result: amq}}, Config: DefaultConfig(), Now: now})
	resets := now.Add(2 * time.Hour)
	m.Usage = &UsageView{Accounts: []AccountUsage{{
		Key: "account", Harness: "claude",
		Limits: []usage.Limit{{Kind: "reached", Name: "five_hour", ResetsAt: &resets, AsOf: now.Add(-5 * time.Minute)}},
		Workers: []WorkerUsage{{Session: "alpha", Handle: "coder", Usage: []Usage{{
			Window: usage.Window5h, In: 120000, Fresh: 120000, LastContextTokens: 120000,
			LastAt: now.Add(-10 * time.Minute), AsOf: now.Add(-10 * time.Minute),
		}}}},
	}}}
	attachUsage(&m)
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	if m.TeamPage.Org == nil || len(m.TeamPage.Org.Teams) != 1 {
		t.Fatalf("chart = %+v", m.TeamPage.Org)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(page.String())
	coder := sourceBlock(t, html, `<aside class="org-detail" id="org-detail-`+(TeamOrgNode{Session: "alpha", Handle: "coder"}).DOMID()+`"`, "</aside>")
	for _, want := range []string{
		`<span class="detail-key">Unread mail</span><span class="detail-value">2 unread messages, oldest 5 min; 1 message that does not wake it</span>`,
		`<span class="detail-key">Owes</span><span class="detail-value">1 open request</span>`,
		`<span class="detail-key">Usage limit</span><span class="detail-value">reached: 5 h limit, resets ` + resets.Local().Format("15:04") + `</span>`,
		`<span class="detail-key">Context</span><span class="detail-value">120.0K tokens in the latest prompt, 10 min ago</span>`,
	} {
		if !strings.Contains(coder, want) {
			t.Errorf("coder details lack %s:\n%s", want, coder)
		}
	}
	lead := sourceBlock(t, html, `<aside class="org-detail" id="org-detail-`+(TeamOrgNode{Session: "alpha", Handle: "alpha-lead"}).DOMID()+`"`, "</aside>")
	if !strings.Contains(lead, `<span class="detail-key">Unread mail</span><span class="detail-value">none</span>`) || strings.Contains(lead, "Owes") || strings.Contains(lead, "Usage limit") || strings.Contains(lead, ">Context<") {
		t.Errorf("lead details name facts it does not have:\n%s", lead)
	}
	data, err := json.Marshal(m.TeamPage.Org)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"unread", "open request", "tokens in the latest prompt", "reached:"} {
		if strings.Contains(string(data), private) {
			t.Errorf("chart JSON gained the page-only fact %q: %s", private, data)
		}
	}
}
