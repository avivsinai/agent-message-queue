package board

import (
	"encoding/json"
	stdhtml "html"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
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
		{Session: "", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "", Handle: "base-coder", Role: "coder", Model: "base-model", ValidHandle: true}},
			{RosterEntry: RosterEntry{Session: "", Handle: "lead", ValidHandle: true}},
		}},
		{Session: "solo", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "solo", Handle: "helper", Model: "solo-model", ValidHandle: true}}}},
	}, Stations: []Station{
		{Session: "base", Handle: "coordinator", State: StationQuiet},
		{Session: "alpha", Handle: "lead", State: StationQuiet},
		{Session: "alpha", Handle: "coder", State: StationStalled},
		{Session: "", Handle: "base-coder", Role: "coder", State: StationWorking, LastActivity: now.Add(-6 * 24 * time.Hour)},
		{Session: "", Handle: "lead", State: StationOff},
		{Session: "solo", Handle: "helper", State: StationWorking, LastActivity: now.Add(-8 * 24 * time.Hour)},
	}}
	m.Asks = []Ask{{Key: "q", Kind: "question", Human: true, From: Participant{Session: "alpha", Handle: "coder"}, Opened: now}}
	m.Inbox.Items = []OwnerItem{{ID: "q", Kind: "question"}}
	snapshot := Snapshot{BaseRoot: root, Messages: map[string]Message{"q": {Key: "q", ID: "q", Session: "alpha", From: "coder", Kind: "question"}}}
	snapshot.fillTeam(&m)
	// Review finding: a base-root group with a team role is a team, as on
	// main, also when the project has named sessions. It stays in --view
	// team, in its JSON and on the Teams page.
	baseTeam := false
	for _, session := range openTeamSessions(m.TeamPage.Sessions) {
		baseTeam = baseTeam || session.Session == "" && len(session.Agents) == 2
	}
	var teamText strings.Builder
	writeTeam(&teamText, m.TeamPage)
	if !baseTeam || !strings.Contains(teamText.String(), "base root") {
		t.Fatalf("the base-root team left Teams when named sessions exist:\n%s", teamText.String())
	}
	raw, err := json.Marshal(teamViewFields(m))
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		Teams []struct {
			Session string
			Agents  []struct{ Handle string }
		}
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	baseJSON := slices.ContainsFunc(fields.Teams, func(team struct {
		Session string
		Agents  []struct{ Handle string }
	}) bool {
		return team.Session == "" && slices.ContainsFunc(team.Agents, func(a struct{ Handle string }) bool { return a.Handle == "base-coder" })
	})
	if !baseJSON {
		t.Fatalf("the base-root team left the --view team JSON: %s", raw)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `id="`+teamSessionID("")+`"`) {
		t.Fatalf("the Teams page has no base-root team section %q", teamSessionID(""))
	}
	if m.TeamPage.Org == nil || len(m.TeamPage.Org.Teams) != 1 || m.TeamPage.Org.Teams[0].Coders[0].State != "waits" {
		t.Fatalf("real TeamOrg waiting projection = %+v", m.TeamPage.Org)
	}
	rows, filters := buildTeamListRows(m, m.TeamPage.Org, m.FlowCards())
	byHandle := map[string]TeamListRow{}
	for _, row := range rows {
		byHandle[row.Handle] = row
	}
	// Review finding: owner waits do not erase the measured stalled state.
	if got := byHandle["coder"].Groups; got != "look you" {
		t.Fatalf("stalled waiting coder groups = %q", got)
	}
	// Non-team stations appear in All and state filters.
	solo := byHandle["helper"]
	if solo.Team != "Not on a team" || solo.Groups != "working" || !solo.NoTeam || solo.Model != "solo-model" {
		t.Fatalf("non-team List row = %+v", solo)
	}
	// A base-root mailbox with no role, identity, wake or presence whose
	// handle a named session also has is a compatibility mailbox, not a seat.
	// A base-root seat with a role is a real seat. Its role makes the base
	// root a team in the menu, so the List names that team; the team has no
	// chart, so the row keeps its own panel.
	for _, row := range rows {
		if row.Session == "" && row.Handle == "lead" {
			t.Fatalf("base compatibility mailbox entered the Teams list: %+v", row)
		}
	}
	if base := byHandle["base-coder"]; !base.NoChart || base.NoTeam || base.Team != "base root" || base.Groups != "working" {
		t.Fatalf("real base-root seat row = %+v", base)
	}
	if len(rows) != 5 {
		t.Fatalf("List rows = %d, want coordinator, lead, coder, and the two non-team seats", len(rows))
	}
	counts := map[string]int{}
	for _, filter := range filters {
		counts[filter.Kind] = filter.Count
	}
	if counts["all"] != 5 || counts["look"] != 1 || counts["you"] != 1 || counts["working"] != 2 {
		t.Fatalf("List filter counts = %v", counts)
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	if !strings.Contains(html, `data-org-open="solo/helper" aria-expanded="false" aria-controls="`+solo.PanelID+`">helper</button>`) || !strings.Contains(html, `<span class="muted">Not on a team</span>`) {
		t.Error("Teams List lacks the non-team row that opens its side panel")
	}
	// An agent last seen 7 days ago or more folds into one line under the
	// table; an agent seen 6 days ago keeps its table row.
	fold := sourceBlock(t, html, `<details class="list-old`, "</details>")
	if !strings.Contains(fold, `<summary>1 agent not seen for 7 days</summary>`) || !strings.Contains(fold, `<li id="`+solo.ID+`" data-team-list-row data-team-list-groups="working">`) ||
		!strings.Contains(fold, `>8 d ago</time>`) || !strings.Contains(html, `<tr id="`+byHandle["base-coder"].ID+`" data-team-list-row`) {
		t.Errorf("the List does not fold only the agent not seen for 7 days: %s", fold)
	}
	// A non-team seat has no chart card and no team page to open. Without a
	// doorbell state its side panel offers no wake check.
	helperPanel := sourceBlock(t, html, `<aside class="org-detail" id="`+solo.PanelID+`"`, "</aside>")
	if strings.Contains(html, `id="org-node-`+(TeamOrgNode{Session: "solo", Handle: "helper"}).DOMID()+`"`) || strings.Contains(helperPanel, "Open team") || strings.Contains(helperPanel, "Copy wake check") {
		t.Errorf("non-team seat gained a chart card, a team page or a wake check: %s", helperPanel)
	}
	if strings.Contains(html, `data-org-open="/lead"`) {
		t.Error("Teams List contains the base compatibility mailbox")
	}
	// Review finding: the summary said "4 wait for you" over the filter
	// "Waiting on you 3". A prompt waits for the owner, as a question does,
	// and the List counts it with the rule the summary uses.
	promptRows, promptFilters := buildTeamListRows(Model{Stations: []Station{{Session: "solo", Handle: "prompt", State: StationDialog}}}, &TeamOrgPage{}, nil)
	if len(promptRows) != 1 || promptRows[0].Groups != "you" || promptFilters[2].Kind != "you" || promptFilters[2].Count != 1 {
		t.Errorf("an agent that waits on a prompt: rows %+v, filters %+v, want it under Waiting on you only", promptRows, promptFilters)
	}
	// Review finding: PR #2767 review found that joined session/handle text could repeat a Team List DOM id.
	collisionRows, _ := buildTeamListRows(Model{Stations: []Station{
		{Session: "a-b", Handle: "c", State: StationWorking},
		{Session: "a", Handle: "b-c", State: StationWorking},
	}}, &TeamOrgPage{}, nil)
	if len(collisionRows) != 2 || collisionRows[0].ID == collisionRows[1].ID {
		t.Fatalf("ambiguous session/handle pairs share a DOM id: %+v", collisionRows)
	}
}

// The owner tells seats with one name apart in the List itself: each such row
// names its session in the panel's words. A name in one row stays alone.
func TestTeamListNamesTheSessionOfARepeatedHandle(t *testing.T) {
	m := Model{GeneratedAt: time.Now(), Stations: []Station{
		{Session: "one", Handle: "builder", State: StationWorking},
		{Session: "two", Handle: "builder", State: StationWorking},
		{Session: "", Handle: "builder", Role: "coder", State: StationWorking},
		{Session: "two", Handle: "reviewer", State: StationWorking},
	}}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for key, want := range map[string]string{
		"one/builder": "AMQ session: one", "two/builder": "AMQ session: two", "/builder": "AMQ session: base root", "two/reviewer": "",
	} {
		cell := sourceBlock(t, html, `<button type="button" class="linkish" data-org-open="`+key+`"`, "</th>")
		if strings.Contains(cell, "AMQ session: ") != (want != "") || !strings.Contains(cell, want) {
			t.Errorf("row %s = %s, want session words %q", key, cell, want)
		}
	}
}

// A seat on no team opens a side panel from the List. The panel names its
// session, its unread mail and the command that messages it, and, when its
// doorbell has a delivery state, says how to check the wake in one plain
// sentence with a Copy button. A command is copied, never shown.
func TestTeamListNoTeamSeatPanelNamesSessionAndWakeCheck(t *testing.T) {
	for _, test := range []struct {
		name  string
		chart bool
	}{
		{"beside a team chart", true},
		// Review finding: with no chart, Teams said "No teams yet" and
		// showed no seat, though seats on no team ran.
		{"with no team chart", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			roster := []RosterSession{{Session: "solo", Agents: []RosterAgent{
				{RosterEntry: RosterEntry{Session: "solo", Handle: "helper", ValidHandle: true, Counted: true, UnreadCount: 2, EligibleCount: 2, OldestEligibleUnreadAgeSeconds: 60,
					DoorbellDelivery: &DoorbellDelivery{State: "claimed"}}},
			}}}
			if test.chart {
				writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
				roster = append(roster, RosterSession{Session: "alpha", Agents: []RosterAgent{
					{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-lead", Role: "lead", ValidHandle: true}},
				}})
			}
			now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
			m := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Roster: roster}
			buildFloor(&m, now, m.Config, now, "")
			(Snapshot{BaseRoot: root}).fillTeam(&m)
			if (m.TeamPage.Org != nil) != test.chart {
				t.Fatalf("team chart = %+v, want chart %t", m.TeamPage.Org, test.chart)
			}
			var out strings.Builder
			if err := WriteHTML(&out, m, ""); err != nil {
				t.Fatal(err)
			}
			html := withoutEmbeddedAssets(out.String())
			var row TeamListRow
			for _, r := range buildTeamHTMLViewPage(m).ListRows {
				if r.Handle == "helper" {
					row = r
				}
			}
			if !row.NoTeam || row.PanelID == "" || row.WakeCheck == nil {
				t.Fatalf("non-team List row = %+v", row)
			}
			if !strings.Contains(html, `data-org-open="solo/helper" aria-expanded="false" aria-controls="`+row.PanelID+`">helper</button>`) {
				t.Fatal("the non-team row does not open its side panel")
			}
			if !test.chart && !strings.Contains(html, `To start a team yourself, run the command in the repository. <button type="button" class="btn small copy" data-command="amq team new"`) {
				t.Fatal("Teams with no team does not give the command that starts one")
			}
			if !strings.Contains(html, `<span class="cell-sub">2 unread messages, oldest 1 min</span>`) {
				t.Fatal("the non-team row does not say its unread mail")
			}
			panel := sourceBlock(t, html, `<aside class="org-detail" id="`+row.PanelID+`"`, "</aside>")
			if !strings.Contains(panel, `data-org-detail="solo/helper"`) || !strings.Contains(panel, `<span class="detail-key">AMQ session</span><span class="detail-value">solo</span>`) {
				t.Fatalf("side panel lacks the seat's session: %s", panel)
			}
			if !strings.Contains(panel, `<span class="detail-key">Unread mail</span><span class="detail-value">2 unread messages, oldest 1 min</span>`) {
				t.Fatalf("side panel lacks the unread mail: %s", panel)
			}
			if !strings.Contains(panel, `To message helper, run the command in the project folder. <button type="button" class="btn small copy" data-command="`) || !strings.Contains(panel, `aria-label="Copy command: message helper">Copy command</button>`) || !strings.Contains(panel, "amq send --session solo --me user --to helper") {
				t.Fatalf("side panel lacks the message command and its Copy button: %s", panel)
			}
			if !strings.Contains(panel, `To see what its wake is doing, run the wake check in the project folder. <button type="button" class="btn small copy" data-command="`) || !strings.Contains(panel, `data-project-folder aria-label="Copy wake check for helper">Copy wake check</button>`) {
				t.Fatalf("side panel lacks the wake check sentence and Copy button: %s", panel)
			}
			if !strings.Contains(panel, "amq wake check --me helper --json --locate-seat") {
				t.Fatalf("Copy button does not copy the wake check: %s", panel)
			}
			visible := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(panel, " ")
			if strings.Contains(visible, "amq") || strings.Contains(visible, root) || strings.Contains(visible, "--") {
				t.Fatalf("side panel shows a command or a path: %s", visible)
			}
		})
	}
}

// A base-root seat on no team gets the same wake check: its Copy button
// inspects the seat in the base root, with no session. The released text
// and the prompt item keep no base-root wake check.
func TestTeamListBaseRootSeatOnNoTeamGetsTheWakeCheck(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	helper := RosterAgent{RosterEntry: RosterEntry{Session: "", Handle: "helper", ValidHandle: true, Counted: true, UnreadCount: 1, EligibleCount: 1, OldestEligibleUnreadAgeSeconds: 60,
		DoorbellDelivery: &DoorbellDelivery{State: "claimed"}, Dialog: &RosterDialog{State: "open", OpenedAt: now.Add(-time.Hour).Format(time.RFC3339)}}}
	m := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Roster: []RosterSession{
		{Session: "", Agents: []RosterAgent{helper}},
		{Session: "alpha", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-lead", Role: "lead", ValidHandle: true}},
		}},
	}}
	buildFloor(&m, now, m.Config, now, "")
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	var row TeamListRow
	for _, r := range buildTeamHTMLViewPage(m).ListRows {
		if r.Session == "" && r.Handle == "helper" {
			row = r
		}
	}
	if !row.NoTeam || row.WakeCheck == nil {
		t.Fatalf("base-root non-team List row = %+v", row)
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	panel := sourceBlock(t, withoutEmbeddedAssets(out.String()), `<aside class="org-detail" id="`+row.PanelID+`"`, "</aside>")
	copied := regexp.MustCompile(`data-command="([^"]*)"[^>]*aria-label="Copy wake check for helper"`).FindStringSubmatch(panel)
	if copied == nil {
		t.Fatalf("side panel lacks the wake check Copy button: %s", panel)
	}
	command := stdhtml.UnescapeString(copied[1])
	if !strings.Contains(command, "amq env --me helper --shell sh") || !strings.Contains(command, "amq wake check --me helper --json --locate-seat") || strings.Contains(command, "--session") {
		t.Fatalf("wake check copies %q, want the base-root inspection", command)
	}
	var text strings.Builder
	writeFloor(&text, m, now, false)
	if !strings.Contains(text.String(), "doorbell: ") || strings.Contains(text.String(), "inspect: ") {
		t.Fatalf("released floor text changed for a base-root seat: %s", text.String())
	}
	if item := dialogOwnerItem(root, helper, now, m.Config); item == nil || item.Read != nil {
		t.Fatalf("released base-root prompt item = %+v, want no wake check", item)
	}
}

// Doing now names the card titles a seat works on, never raw card ids such
// as a GitHub pull request reference.
func TestTeamListDoingNowNamesCardTitles(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	coder := Owner{Kind: OwnerAgent, Session: "alpha", Handle: "coder"}
	m := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Roster: []RosterSession{
		{Session: "alpha", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "lead", Role: "lead", ValidHandle: true}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder", Role: "coder", ValidHandle: true, Counted: true}},
		}},
	}, Columns: []ColumnView{{ID: "doing", Cards: []Card{
		{ID: "github.com/demo/project#12", Title: "Fix the login redirect", Stage: StageInProgress, StageSince: now.Add(-time.Hour), Owners: []Owner{coder}},
		{ID: "beads:/work/.beads:demo-9", Stage: StageReady, StageSince: now.Add(-2 * time.Hour), Owners: []Owner{coder}},
	}}}}
	buildFloor(&m, now, m.Config, now, "")
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	rows, _ := buildTeamListRows(m, m.TeamPage.Org, m.FlowCards())
	var doing string
	for _, row := range rows {
		if row.Handle == "coder" {
			doing = row.Doing
		}
	}
	if doing != "Fix the login redirect; 1 task with no title" {
		t.Fatalf("coder Doing now = %q, want the card title and the untitled count", doing)
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	teams := viewHTML(t, withoutEmbeddedAssets(out.String()), `<section class="view view-team"`)
	for _, id := range []string{"github.com/demo/project#12", "demo-9"} {
		if strings.Contains(teams, id) {
			t.Errorf("Teams shows the card id %q", id)
		}
	}
}

// noTeamAsksModel is a project with the chart team alpha and two seats on
// no team that ask the owner: helper, in the session solo that has no team
// record, asks a question, and base-coder, in the base root, asks for a
// review. Every seat last sent mail `ago` before the board read. Extra seats
// join the roster, and more messages join the queue. Each message lives
// under the base root, in its session's folder, as the amq source writes it.
func noTeamAsksModel(t *testing.T, ago time.Duration, extra []RosterEntry, more ...Message) Model {
	t.Helper()
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	asked := requestNow.Add(-ago)
	messages := append([]Message{
		requestMessage("solo-question", format.KindQuestion, "p2p/helper__user", "helper", []string{reservedHuman}, "solo", asked),
		requestMessage("base-review", format.KindReviewRequest, "p2p/base-coder__user", "base-coder", []string{reservedHuman}, "", asked),
	}, more...)
	for i := range messages {
		m := &messages[i]
		m.Namespace, m.Key = root, root+"#"+m.ID
		m.Root = filepath.Join(root, m.Session)
		m.Copies[0].Root = m.Root
	}
	s := requestSnapshot(messages...)
	s.BaseRoot, s.Input.Now = root, requestNow
	amq := &s.Input.Results[0].Result
	amq.AMQ.Sessions = []SessionInfo{{Name: "", Path: root}, {Name: "alpha", Path: filepath.Join(root, "alpha")}, {Name: "solo", Path: filepath.Join(root, "solo")}}
	amq.Roster = append([]RosterEntry{
		{Session: "alpha", Handle: "alpha-lead", Role: "lead", ValidHandle: true, Counted: true, LastSentAt: asked},
		{Session: "solo", Handle: "helper", ValidHandle: true, Counted: true, LastSentAt: asked},
		{Session: "", Handle: "base-coder", Role: "coder", ValidHandle: true, Counted: true, LastSentAt: asked},
	}, extra...)
	m := s.Project(DefaultConfig(), requestNow, "test")
	s.fillTeam(&m)
	if len(m.Inbox.Items) != len(messages) || m.TeamPage.Org == nil || len(m.TeamPage.Org.Teams) != 1 {
		t.Fatalf("fixture: %d Inbox items, chart %+v", len(m.Inbox.Items), m.TeamPage.Org)
	}
	return m
}

// teamsHTML is the Teams view of the page the board writes for m.
func teamsHTML(t *testing.T, m Model) string {
	t.Helper()
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	return viewHTML(t, withoutEmbeddedAssets(out.String()), `<section class="view view-team"`)
}

// Review finding: a seat in a session with no team record, or a seat on no
// team, that asked the owner something was not counted on Teams. The Inbox
// held the question, but the summary and the pill said "No one waits for
// you" and the seat's List row said "no signal". A seat that stays quiet
// past the liveness window is no station any more, but its ask still waits.
func TestTeamListCountsQuestionsFromSeatsOnNoTeam(t *testing.T) {
	for _, test := range []struct {
		name     string
		ago      time.Duration
		stations int
	}{
		{"seats with recent mail", time.Minute, 3},
		{"seats quiet past the liveness window", 31 * time.Minute, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := noTeamAsksModel(t, test.ago, nil)
			if len(m.Stations) != test.stations {
				t.Fatalf("fixture: %d stations, want %d", len(m.Stations), test.stations)
			}
			team := teamsHTML(t, m)
			// Review finding: the summary said "1 agent" over a List of 3 and
			// named the agents on no team only when they waited. Its total is
			// the List's total, and it says how many are on no team.
			if !strings.Contains(team, `data-team-org-summary>3 agents: 2 in 2 teams, 1 not on a team. 2 wait for you`) || !strings.Contains(team, `data-team-list-filter="all" aria-pressed="false">All 3</button>`) {
				t.Errorf("the Teams summary does not count the seats on no team as the List does:\n%s", sourceBlock(t, team, `<header class="org-head">`, "</header>"))
			}
			// The pill opens the details of the first seat that waits: here
			// the List panel of a seat on no team.
			pill := regexp.MustCompile(`class="waits-pill" data-org-open="([^"]*)"><span class="pill-dot" aria-hidden="true"></span>2 wait for you</button>`).FindStringSubmatch(team)
			if pill == nil || !strings.Contains(team, `data-org-detail="`+pill[1]+`"`) || strings.Contains(team, "No one waits for you") {
				t.Errorf("the pill does not count the seats on no team that wait:\n%s", sourceBlock(t, team, `<header class="org-head">`, "</header>"))
			}
			if !strings.Contains(team, `data-team-list-filter="you" aria-pressed="false">Waiting on you 2</button>`) {
				t.Error("the Waiting on you filter does not count the seats on no team")
			}
			rows := map[string]TeamListRow{}
			for _, row := range buildTeamHTMLViewPage(m).ListRows {
				rows[row.Handle] = row
			}
			for handle, head := range map[string]string{"helper": "1 question waits for you", "base-coder": "1 review waits for you"} {
				row := rows[handle]
				// An agent that waits for you is in no other state filter:
				// the filters count the state word the row shows.
				if !row.OffChart() || row.StateWord != "waits for you" || row.Groups != "you" {
					t.Errorf("%s List row = %+v, want a seat with no chart card that waits for you", handle, row)
					continue
				}
				panel := sourceBlock(t, team, `<aside class="org-detail" id="`+row.PanelID+`"`, "</aside>")
				if !strings.Contains(panel, `<div class="ask-head">`+head+`</div>`) || !strings.Contains(panel, `<li>subject `) || !strings.Contains(panel, `>Answer in Inbox</a>`) {
					t.Errorf("%s panel does not list what waits for you: %s", handle, panel)
				}
			}
		})
	}
}

// A team seat with no declared role that asked the owner something was not
// counted on Teams. The team conversation keeps the asks
// of declared roles only, so the chart showed the seat without its question
// and the summary did not count it, while the Inbox did.
func TestTeamsCountsQuestionsFromTeamSeatsWithNoRole(t *testing.T) {
	asked := requestNow.Add(-time.Minute)
	m := noTeamAsksModel(t, time.Minute,
		[]RosterEntry{{Session: "alpha", Handle: "alpha-helper", ValidHandle: true, Counted: true, LastSentAt: asked}},
		requestMessage("alpha-question", format.KindQuestion, "p2p/alpha-helper__user", "alpha-helper", []string{reservedHuman}, "alpha", asked))
	others := m.TeamPage.Org.Teams[0].Others
	if len(others) != 1 || others[0].Handle != "alpha-helper" || len(others[0].Questions()) != 0 {
		t.Fatalf("fixture: alpha's seats with no role = %+v, want alpha-helper with no question in the model's chart", others)
	}
	team := teamsHTML(t, m)
	if !strings.Contains(team, `data-team-org-summary>4 agents: 3 in 2 teams, 1 not on a team. 3 wait for you`) || !strings.Contains(team, `<span class="pill-dot" aria-hidden="true"></span>3 wait for you</button>`) {
		t.Errorf("the Teams summary and pill do not count the team seat with no role:\n%s", sourceBlock(t, team, `<header class="org-head">`, "</header>"))
	}
	if !strings.Contains(team, `data-team-list-filter="you" aria-pressed="false">Waiting on you 3</button>`) {
		t.Error("the Waiting on you filter does not count the team seat with no role")
	}
	panel := sourceBlock(t, team, `data-org-detail="alpha/alpha-helper"`, "</aside>")
	if !strings.Contains(panel, `<div class="ask-head">1 question waits for you</div>`) || !strings.Contains(panel, `<li>subject alpha-question</li>`) {
		t.Errorf("the chart panel of the seat with no role does not list its question: %s", panel)
	}
	var row TeamListRow
	for _, r := range buildTeamHTMLViewPage(m).ListRows {
		if r.Handle == "alpha-helper" {
			row = r
		}
	}
	if row.NoTeam || row.Team != "alpha" || row.StateWord != "waits for you" {
		t.Errorf("alpha-helper List row = %+v, want a seat of alpha that waits for you", row)
	}
	// alpha's own Agents list on the same page says it too.
	agent := sourceBlock(t, team, `<div class="team-agent" data-team-agent="alpha-helper">`, `</span></div>`)
	if !strings.Contains(agent, `<span class="org-ask">subject alpha-question</span>`) || !strings.Contains(agent, `<span class="org-chip s-waits"><span class="org-dot" aria-hidden="true"></span>waits for you`) {
		t.Errorf("alpha's Agents list does not show that alpha-helper waits for you: %s", agent)
	}
	if title := sourceBlock(t, team, `<div class="team-title"><h1 id="heading-`+teamSessionID("alpha")+`">`, "</div>"); !strings.Contains(title, `<span class="org-chip s-waits"><span class="org-dot" aria-hidden="true"></span>waits for you</span>`) {
		t.Errorf("alpha's title does not say the team waits for you: %s", title)
	}
	// The JSON and the text read the model, which keeps the asks out.
	for _, session := range m.TeamPage.Sessions {
		for _, face := range session.Agents {
			if face.Handle == "alpha-helper" && len(face.PageAsks()) != 0 {
				t.Errorf("the page wrote its asks into the model's Agents: %+v", face)
			}
		}
	}
	if others := m.TeamPage.Org.Teams[0].Others; len(others[0].Questions()) != 0 {
		t.Errorf("the page wrote its asks into the model's chart: %+v", others)
	}
}

// Review finding: with two coordinators recorded, also when the second one
// is an old mailbox, the chart has no root, and Teams said "No one waits
// for you" while a coordinator's question waited. The List skipped every
// coordinator, so the question was in no row, summary, pill or filter,
// and a coordinator in a team's session was skipped with that session.
func TestTeamsCountsAQuestionFromACoordinatorTheChartCannotPlace(t *testing.T) {
	for _, test := range []struct {
		name, session, asker, other, otherSession string
	}{
		{"the base root", "", "boss", "old-boss", "solo"},
		{"a team's session", "alpha", "alpha-boss", "boss", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			asked := requestNow.Add(-time.Minute)
			m := noTeamAsksModel(t, time.Minute,
				[]RosterEntry{
					{Session: test.session, Handle: test.asker, Role: "coordinator", ValidHandle: true, Counted: true, LastSentAt: asked},
					{Session: test.otherSession, Handle: test.other, Role: "coordinator", ValidHandle: true, Counted: true, LastSentAt: asked},
				},
				requestMessage("coordinator-question", format.KindQuestion, "p2p/"+test.asker+"__user", test.asker, []string{reservedHuman}, test.session, asked))
			if m.TeamPage.Org.Root != nil || m.TeamPage.Org.CoordinatorNote != "2 coordinators recorded" {
				t.Fatalf("fixture: chart root %+v, note %q, want no root for two coordinators", m.TeamPage.Org.Root, m.TeamPage.Org.CoordinatorNote)
			}
			team := teamsHTML(t, m)
			if !strings.Contains(team, `data-team-org-summary>4 agents: 2 in 2 teams, 2 not on a team. 3 wait for you`) || !strings.Contains(team, `<span class="pill-dot" aria-hidden="true"></span>3 wait for you</button>`) || !strings.Contains(team, `data-team-list-filter="you" aria-pressed="false">Waiting on you 3</button>`) {
				t.Errorf("the summary, the pill or the filter does not count the coordinator's question:\n%s", sourceBlock(t, team, `<header class="org-head">`, "</header>"))
			}
			rows := map[string]TeamListRow{}
			for _, row := range buildTeamHTMLViewPage(m).ListRows {
				rows[row.Handle] = row
			}
			row, ok := rows[test.asker]
			if !ok || row.StateWord != "waits for you" {
				t.Fatalf("%s List row = %+v, want the coordinator that waits for you", test.asker, row)
			}
			if panel := sourceBlock(t, team, `<aside class="org-detail" id="`+row.PanelID+`"`, "</aside>"); !strings.Contains(panel, `<li>subject coordinator-question</li>`) {
				t.Errorf("the coordinator's panel does not list its question: %s", panel)
			}
			// The coordinator that does not wait stays off the List.
			if row, ok := rows[test.other]; ok {
				t.Errorf("%s is on the List: %+v", test.other, row)
			}
		})
	}
}

// Review finding: a second coordinator that the chart does not place had no
// row on Teams while a prompt in its terminal waited for the owner.
func TestTeamListNamesAnUnplacedCoordinatorThatWaitsOnAPrompt(t *testing.T) {
	m := Model{
		Roster:   []RosterSession{{Session: "ops", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "ops", Handle: "second", Role: "coordinator", ValidHandle: true}}}}},
		Stations: []Station{{Session: "ops", Handle: "second", Role: "coordinator", State: StationDialog}},
	}
	rows, _ := buildTeamListRows(m, nil, nil)
	if len(rows) != 1 || rows[0].Handle != "second" || rows[0].StateWord != "waits on a prompt" || rows[0].Groups != "you" {
		t.Fatalf("List rows = %+v, want the coordinator that waits on a prompt", rows)
	}
}

// Review finding: the fold of agents not seen for 7 days hid an agent that
// needs a look, one with unread mail and one with a task; it named two agents
// of one name without their sessions; and it closed on a live update, which
// keeps open only a disclosure with the shared class and an id.
func TestTeamListSessionlessCardUsesOnlyLatestActiveSeat(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name                string
		firstAge, secondAge time.Duration
		wantSession         string
	}{
		{name: "one seat active", firstAge: time.Hour, secondAge: 32 * 24 * time.Hour, wantSession: "one"},
		{name: "newest of two active seats", firstAge: 2 * time.Hour, secondAge: time.Hour, wantSession: "two"},
		{name: "equal latest activity is ambiguous", firstAge: time.Hour, secondAge: time.Hour},
		{name: "no seat active", firstAge: 25 * time.Hour, secondAge: 32 * 24 * time.Hour},
	} {
		t.Run(test.name, func(t *testing.T) {
			seat := func(session string, activityAge time.Duration) RosterAgent {
				return RosterAgent{RosterEntry: RosterEntry{
					Session: session, Handle: "codex", Role: "coder", Model: "gpt", ValidHandle: true, Counted: true,
					LastSentAt: now.Add(-activityAge), Doorbell: &SeatDoorbell{ProcessGone: true},
				}}
			}
			m := Model{GeneratedAt: now, Config: DefaultConfig(), Roster: []RosterSession{
				{Session: "one", Agents: []RosterAgent{seat("one", test.firstAge)}},
				{Session: "two", Agents: []RosterAgent{seat("two", test.secondAge)}},
			}, Columns: []ColumnView{{ID: "doing", Cards: []Card{{
				ID: "card-1", Title: "Fix the team page", Stage: StageInProgress, StageSince: now.Add(-time.Hour),
				Owners: []Owner{{Kind: OwnerAgent, Handle: "codex"}},
			}}}}}
			buildFloor(&m, now, m.Config, now, "")
			rows, _ := buildTeamListRows(m, nil, m.FlowCards())
			if len(rows) != 2 {
				t.Fatalf("List has %d rows, want both same-handle seats: %+v", len(rows), rows)
			}
			for _, row := range rows {
				want := "assigned to codex, session not known"
				if row.Session == test.wantSession {
					want = "Fix the team page"
				}
				if row.Doing != want {
					t.Errorf("%s/codex Doing now = %q, want %q", row.Session, row.Doing, want)
				}
			}
		})
	}
}

// Regression agent-message-queue-crj9r: role-less mailboxes with no measured
// activity stayed outside the old fold and filled Teams with no-signal rows.
func TestTeamListFoldsUnmeasuredOldSeatsOnlyWhenNothingKeepsThem(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name         string
		role, model  string
		state        StationState
		lastActivity time.Time
		unread       int
		waiting      bool
		wantOld      bool
	}{
		{name: "no activity", state: StationNotMeasured, wantOld: true},
		{name: "declared role", role: "coder", state: StationNotMeasured},
		{name: "declared model", model: "gpt", state: StationNotMeasured},
		{name: "open owner question", state: StationNotMeasured, waiting: true},
		{name: "unread owner mail", state: StationNotMeasured, unread: 1},
		{name: "recent activity", state: StationOff, lastActivity: now.Add(-time.Hour)},
		{name: "open prompt", state: StationDialog},
	} {
		t.Run(test.name, func(t *testing.T) {
			entry := RosterEntry{Session: "alpha", Handle: "old", Role: test.role, Model: test.model, ValidHandle: true, Counted: true, UnreadCount: test.unread}
			m := Model{GeneratedAt: now, Config: DefaultConfig(),
				Roster:   []RosterSession{{Session: "alpha", Agents: []RosterAgent{{RosterEntry: entry}}}},
				Stations: []Station{{Session: "alpha", Handle: "old", Role: test.role, State: test.state, LastActivity: test.lastActivity, Counted: true, Unread: test.unread}},
			}
			if test.waiting {
				m.TeamPage.ownerWaiting = []TeamOwnerQuestion{{FromSession: "alpha", By: "old"}}
			}
			rows, _ := buildTeamListRows(m, &TeamOrgPage{}, nil)
			if len(rows) != 1 || rows[0].Old != test.wantOld {
				t.Fatalf("rows = %+v, want old=%t", rows, test.wantOld)
			}
		})
	}
}

func TestTeamSummaryCountsFoldedUnmeasuredSeatsAsOld(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	m := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(),
		Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "lead", Role: "lead", Model: "opus", ValidHandle: true}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "old-one", ValidHandle: true, Counted: true}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "old-two", ValidHandle: true, Counted: true}},
		}}},
		Stations: []Station{
			{Session: "alpha", Handle: "lead", Role: "lead", State: StationWorking, LastActivity: now},
			{Session: "alpha", Handle: "old-one", State: StationNotMeasured, Counted: true},
			{Session: "alpha", Handle: "old-two", State: StationNotMeasured, Counted: true},
		},
	}
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	team := teamsHTML(t, m)
	summary := strings.TrimPrefix(sourceBlock(t, team, `<p class="org-summary" data-team-org-summary>`, "</p>"), `<p class="org-summary" data-team-org-summary>`)
	if summary != "3 agents in 1 team. 1 running, and 2 old." {
		t.Fatalf("Teams summary = %q", summary)
	}
	fold := sourceBlock(t, team, `<details class="list-old`, "</details>")
	if !strings.Contains(fold, `<summary>2 agents not seen for 7 days</summary>`) {
		t.Fatalf("old fold = %s", fold)
	}
}

func TestTeamListFoldsOnlyAgentsThatNothingWaitsOn(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	seen := now.Add(-8 * 24 * time.Hour)
	team := teamsHTML(t, Model{GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Stations: []Station{
		{Session: "one", Handle: "at-limit", State: StationLimit, LastActivity: seen},
		{Session: "one", Handle: "has-mail", State: StationOff, Counted: true, Unread: 2, LastActivity: seen},
		{Session: "one", Handle: "has-task", State: StationOff, Now: []string{"card-1"}, LastActivity: seen},
		{Session: "one", Handle: "gone", State: StationOff, LastActivity: seen},
		{Session: "two", Handle: "gone", State: StationOff, LastActivity: seen},
	}})
	fold := sourceBlock(t, team, `<details class="list-old`, "</details>")
	if !strings.HasPrefix(fold, `<details class="list-old item-details" id="team-list-old" data-team-list-old>`) {
		t.Errorf("a live update closes the fold: %.90s", fold)
	}
	for _, handle := range []string{"at-limit", "has-mail", "has-task"} {
		if strings.Contains(fold, `>`+handle+`</button>`) || !strings.Contains(team, `>`+handle+`</button>`) {
			t.Errorf("the fold hides %s", handle)
		}
	}
	if !strings.Contains(fold, `<summary>2 agents not seen for 7 days</summary>`) {
		t.Errorf("the fold does not count the two agents that nothing waits on: %s", fold)
	}
	for _, session := range []string{"one", "two"} {
		if !strings.Contains(fold, `>gone</button><span>AMQ session: `+session+`</span>`) {
			t.Errorf("the fold does not name the session %s of a repeated name: %s", session, fold)
		}
	}
}
