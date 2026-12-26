package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	teamlayer "github.com/avivsinai/agent-message-queue/internal/team"
)

// teamEveryStateModel is two recorded teams and a coordinator, built by
// fillTeam, with one seat in every chip state: running, idle, waits for
// you, needs a look, off and the state with no report from the seat.
func teamEveryStateModel(t *testing.T, launches ...SessionInfo) Model {
	t.Helper()
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	writeTeamRecordAt(t, root, "beta", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	seat := func(session, handle, role string) RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{Session: session, Handle: handle, Role: role}}
	}
	m := Model{
		Dir: "/home/owner/proj", BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), labelKey: testLabelKey,
		Roster: []RosterSession{
			{Session: "base", Agents: []RosterAgent{seat("base", "hub", "coordinator")}},
			{Session: "alpha", Agents: []RosterAgent{seat("alpha", "alpha-lead", "lead"), seat("alpha", "alpha-1", "coder"), seat("alpha", "alpha-2", "coder")}},
			{Session: "beta", Agents: []RosterAgent{seat("beta", "beta-lead", "lead"), seat("beta", "beta-1", "coder"), seat("beta", "beta-2", "coder")}},
		},
		Stations: []Station{
			{Session: "base", Handle: "hub", State: StationWorking},
			{Session: "alpha", Handle: "alpha-lead", State: StationQuiet},
			{Session: "alpha", Handle: "alpha-1", State: StationWorking},
			{Session: "alpha", Handle: "alpha-2", State: StationWorking},
			{Session: "beta", Handle: "beta-lead", State: StationStalled},
			{Session: "beta", Handle: "beta-1", State: StationOff},
			{Session: "beta", Handle: "beta-2", State: StationNotMeasured},
		},
		Asks:           []Ask{{Key: "q1", Kind: "question", Human: true, Subject: "Pick a path", From: Participant{Session: "alpha", Handle: "alpha-2"}, Opened: now}},
		LaunchSessions: launches,
	}
	m.Inbox.Items = []OwnerItem{{ID: "q1", Kind: "question", Title: "Pick a path"}}
	snapshot := Snapshot{BaseRoot: root, Messages: map[string]Message{
		"q1": {Key: "q1", ID: "q1", Session: "alpha", From: "alpha-2", To: []string{"user"}, Kind: "question", Subject: "Pick a path", Created: now.Format(time.RFC3339)},
	}}
	snapshot.fillTeam(&m)
	if m.TeamPage.Org == nil {
		t.Fatal("fixture built no team chart")
	}
	return m
}

func teamEveryStateHTML(t *testing.T, m Model) string {
	t.Helper()
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	return page.String()
}

// The Teams summary names a count for every state that has seats, idle and
// needs a look included, and those counts add up to the agent total.
func TestTeamSummaryCountsEveryStateAndAddsUpToTheAgentTotal(t *testing.T) {
	html := teamEveryStateHTML(t, teamEveryStateModel(t))
	match := regexp.MustCompile(`data-team-org-summary>([^<]*)<`).FindStringSubmatch(html)
	if len(match) != 2 {
		t.Fatal("the Teams summary is missing")
	}
	summary := match[1]
	const want = "7 agents in 2 teams. 1 waits for you, 2 running, 1 idle, 1 needs a look, 1 off, 1 no signal."
	if summary != want {
		t.Fatalf("summary = %q, want %q", summary, want)
	}
	total, rest, _ := strings.Cut(summary, " agents in ")
	_, counts, _ := strings.Cut(rest, ". ")
	sum := 0
	for _, n := range regexp.MustCompile(`\d+`).FindAllString(counts, -1) {
		value, _ := strconv.Atoi(n)
		sum += value
	}
	if strconv.Itoa(sum) != total {
		t.Fatalf("the counts add up to %d, the summary names %s agents", sum, total)
	}
}

// teamsSection is the Teams view of a served page, without the page's
// embedded JSON model.
func teamsSection(t *testing.T, html string) string {
	t.Helper()
	start := strings.Index(html, `<section class="view view-team"`)
	if start < 0 {
		t.Fatal("Teams section is missing")
	}
	depth := 0
	for at := start; at < len(html); at++ {
		switch {
		case strings.HasPrefix(html[at:], "<section"):
			depth++
		case strings.HasPrefix(html[at:], "</section>"):
			if depth--; depth == 0 {
				return html[start : at+len("</section>")]
			}
		}
	}
	t.Fatal("Teams section does not close")
	return ""
}

// A seat the board has no report from has one word on the whole page, "no
// signal": its chart chip, its details, its row in the team and in the List,
// the legend and the summary. The CLI text and the JSON keep "not measured".
func TestTeamPageSaysNoSignalForASeatWithoutReportEverywhere(t *testing.T) {
	m := teamEveryStateModel(t)
	section := teamsSection(t, teamEveryStateHTML(t, m))
	chip := `<span class="org-chip s-unknown"><span class="org-dot" aria-hidden="true"></span>no signal</span>`
	// One chip on the chart node, one in its details, one in its team's agent list.
	if got := strings.Count(section, chip); got != 3 {
		t.Errorf("no signal chips = %d, want the chart node, its details and its team row", got)
	}
	for _, want := range []string{
		`<td data-label="State">no signal</td>`,
		"1 off, 1 no signal.",
		`<span class="legend-dot s-unknown" aria-hidden="true"></span>no signal</span>`,
	} {
		if !strings.Contains(section, want) {
			t.Errorf("Teams page lacks %q", want)
		}
	}
	for _, other := range []string{"not measured", "Not measured", ">unknown<", " unknown.", "Unknown<"} {
		if strings.Contains(section, other) {
			t.Errorf("Teams page still names the seat %q", other)
		}
	}
	// writeTeam prints the chart's seat lines, then each team's agent lines.
	var text strings.Builder
	writeTeam(&text, m.TeamPage)
	if got := strings.Count(text.String(), "not measured"); got != 2 || strings.Contains(text.String(), "no signal") {
		t.Errorf("CLI text says not measured %d times, want the chart line and the team line:\n%s", got, text.String())
	}
	data, err := json.Marshal(m.TeamPage.Org)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"state":"not_measured","state_word":"not measured"`) {
		t.Errorf("JSON lost the released state word: %s", data)
	}
}

// The team's facts line on the page names the lead as "Team lead: <handle>",
// so the role and the handle do not run together. The CLI text keeps its
// released words.
func TestTeamPageFactsNameTheTeamLeadApartFromItsHandle(t *testing.T) {
	m := teamEveryStateModel(t)
	section := teamsSection(t, teamEveryStateHTML(t, m))
	if want := `<p class="team-facts">Repo repo · Team lead: alpha-lead · 2 coders · open since Dec 1, 2026</p>`; !strings.Contains(section, want) {
		t.Errorf("Teams page lacks %q", want)
	}
	if strings.Contains(section, "team lead alpha-lead") {
		t.Error("the page runs the role and the handle together")
	}
	var text strings.Builder
	writeTeam(&text, m.TeamPage)
	if !strings.Contains(text.String(), "  Repo repo · team lead alpha-lead · 2 coders · open since Dec 1, 2026\n") {
		t.Errorf("CLI text lost the released facts line:\n%s", text.String())
	}
}

// A running team shows no close status until the owner asks to close it. The
// close preview of every team with a live seat is action_required, which is
// not a close request. The Ask button and its status line stay, and the page
// script fills that line once the owner asks the team lead to close.
func TestTeamPageShowsNoCloseStatusUntilACloseIsAsked(t *testing.T) {
	m := teamEveryStateModel(t, SessionInfo{Name: "alpha", Agents: []string{"alpha-lead", "alpha-1", "alpha-2"}, Close: &LaunchCloseState{Outcome: "action_required"}})
	var page strings.Builder
	if err := writeLiveHTML(&page, m, "owner-token", ""); err != nil {
		t.Fatal(err)
	}
	section := teamsSection(t, page.String())
	launch := regexp.MustCompile(`(?s)<div class="session-launch" data-close-outcome="action_required" data-session="alpha">(.*?)</div>`).FindStringSubmatch(section)
	if len(launch) != 2 {
		t.Fatal("the running team has no close controls")
	}
	for _, want := range []string{`data-ask-close data-session="alpha" data-lead="alpha-lead">Ask the team lead to close the team</button>`, `<span class="session-launch-result" role="status" aria-live="polite"></span>`} {
		if !strings.Contains(launch[1], want) {
			t.Errorf("close controls lack %q:\n%s", want, launch[1])
		}
	}
	for _, status := range []string{"session-launch-state", "still running", "aiting for the team to exit"} {
		if strings.Contains(launch[1], status) {
			t.Errorf("a team nobody asked to close shows the close status %q", status)
		}
	}
}

// The close controls hold the hidden Copy button that the page script fills
// with the check command when a close is unconfirmed. The script finds it
// inside the same close controls. A page without write authority has none.
func TestTeamPageLaunchRowHoldsTheHiddenCheckCopyButton(t *testing.T) {
	m := teamEveryStateModel(t, SessionInfo{Name: "alpha", Agents: []string{"alpha-lead", "alpha-1", "alpha-2"}, Close: &LaunchCloseState{Outcome: "action_required"}})
	var page strings.Builder
	if err := writeLiveHTML(&page, m, "owner-token", ""); err != nil {
		t.Fatal(err)
	}
	launch := regexp.MustCompile(`(?s)<div class="session-launch" data-close-outcome="action_required" data-session="alpha">(.*?)</div>`).FindStringSubmatch(teamsSection(t, page.String()))
	if len(launch) != 2 {
		t.Fatal("the running team has no close controls")
	}
	if want := `<span class="session-launch-result" role="status" aria-live="polite"></span><button type="button" class="btn small copy" data-launch-check data-project-folder hidden>Copy check command</button>`; !strings.Contains(launch[1], want) {
		t.Fatalf("close controls lack the hidden check Copy button:\n%s", launch[1])
	}
	readOnly := teamsSection(t, teamEveryStateHTML(t, m))
	if strings.Contains(readOnly, "data-launch-check") {
		t.Fatal("a page without write authority has the check Copy button")
	}
}

func TestPlainModelNameSaysClaudeModelsInPlainWords(t *testing.T) {
	for id, want := range map[string]string{
		"claude-sonnet-4-5-20250929":                      "Sonnet 4.5",
		"claude-opus-4-1-20250805":                        "Opus 4.1",
		"claude-sonnet-4-20250514":                        "Sonnet 4",
		"claude-3-5-sonnet-20241022":                      "Sonnet 3.5",
		"anthropic/claude-haiku-4-5":                      "Haiku 4.5",
		"claude-opus-4-6[1m]":                             "Opus 4.6",
		"opus":                                            "Opus",
		" Sonnet ":                                        "Sonnet",
		"provider/shared-model":                           "shared-model",
		"claude-sonnet-4-5-latest":                        "Sonnet 4.5",
		"claude-3-5-sonnet-latest":                        "Sonnet 3.5",
		"claude-opus-4-1@20250805":                        "Opus 4.1",
		"claude-opus-5@20260101":                          "Opus 5",
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0":    "Sonnet 4.5",
		"anthropic.claude-3-5-sonnet-20241022-v2:0":       "Sonnet 3.5",
		"global.anthropic.claude-haiku-4-5-20251001-v1:0": "Haiku 4.5",
		"gpt-5.2-codex":                                   "GPT-5.2 Codex",
		"gpt-5.1-codex-max":                               "GPT-5.1 Codex Max",
		"gpt-5":                                           "GPT-5",
		"openai/gpt-4o":                                   "GPT-4o",
		"gpt-oss-120b":                                    "gpt-oss-120b",
		"o3":                                              "o3",
		"sonnet-4-5":                                      "sonnet-4-5",
		"":                                                "",
	} {
		if got := plainModelName(id); got != want {
			t.Errorf("plainModelName(%q) = %q, want %q", id, got, want)
		}
	}
}

// A seat's model on the Teams page is in plain words. It names the model the
// seat's usage reports, never says "not yet reported" when usage reports one,
// and shows no raw model id. The CLI text keeps its released words.
func TestTeamPageNamesTheReportedModelInPlainWords(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	const reported = "claude-sonnet-4-5-20250929"
	seat := func(handle, role, model string) RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: handle, Role: role, Model: model}}
	}
	worker := func(handle string) WorkerUsage {
		return WorkerUsage{Session: "alpha", Handle: handle, Models: []ModelUsage{{Model: reported}}}
	}
	m := Model{
		Dir: "/home/owner/proj", GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), labelKey: testLabelKey,
		Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{seat("alpha-lead", "lead", "opus"), seat("alpha-1", "coder", "sonnet"), seat("alpha-2", "coder", "sonnet")}}},
		Stations: []Station{
			{Session: "alpha", Handle: "alpha-lead", State: StationWorking},
			{Session: "alpha", Handle: "alpha-1", State: StationWorking},
			{Session: "alpha", Handle: "alpha-2", State: StationQuiet},
		},
		Usage: &UsageView{Accounts: []AccountUsage{{Workers: []WorkerUsage{worker("alpha-lead"), worker("alpha-1")}}}},
	}
	(Snapshot{BaseRoot: t.TempDir()}).fillTeam(&m)
	section := teamsSection(t, teamEveryStateHTML(t, m))
	for _, want := range []string{
		`<span class="team-agent-name">alpha-lead</span><span class="team-model">Team lead · Opus requested · runs Sonnet 4.5</span>`,
		`<span class="team-agent-name">alpha-1</span><span class="team-model">Coder · Sonnet 4.5</span>`,
		`<span class="team-agent-name">alpha-2</span><span class="team-model">Coder · Sonnet requested · not yet reported</span>`,
	} {
		if !strings.Contains(section, want) {
			t.Errorf("Teams page lacks %q", want)
		}
	}
	if strings.Contains(section, reported) {
		t.Error("Teams page shows a raw model id")
	}
	var text strings.Builder
	writeTeam(&text, m.TeamPage)
	if !strings.Contains(text.String(), "alpha-1 · Coder · sonnet requested · not yet reported · running") {
		t.Errorf("CLI text lost its released words:\n%s", text.String())
	}
}

// A team whose coordinator has sent no message yet says "No mission set
// yet." on the page. A team with a mission shows that message instead. The
// CLI text keeps its released line.
func TestTeamPageSaysNoMissionSetYetWithoutAMission(t *testing.T) {
	m := teamEveryStateModel(t)
	section := teamsSection(t, teamEveryStateHTML(t, m))
	want := `<h2>Mission</h2>
          <p>No mission set yet.</p><p class="team-small">The coordinator has sent the team lead no message yet.</p>`
	if strings.Count(section, want) != 2 || strings.Contains(section, "Not in the team record.") {
		t.Errorf("the two teams without a mission lack %q", want)
	}
	var text strings.Builder
	writeTeam(&text, m.TeamPage)
	if !strings.Contains(text.String(), "  Mission: not in the team record\n") {
		t.Errorf("CLI text lost its released mission line:\n%s", text.String())
	}
}

// A chart card names the same model as the seat's details panel and its List
// row. A coordinator with no declared model shows the model its usage
// reports. A coder that runs another model than it asked for names the model
// it runs on its card, and the details panel and the List say both.
func TestTeamChartCardNamesTheSameModelAsTheDetailsAndTheList(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	recordPath := filepath.Join(root, "extensions", "amq-team", "teams", "alpha.json")
	data, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var record teamlayer.Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record.Coders[0].Model = "opus"
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	seat := func(session, handle, role, model string) RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{Session: session, Handle: handle, Role: role, Model: model}}
	}
	worker := func(session, handle, model string) WorkerUsage {
		return WorkerUsage{Session: session, Handle: handle, Models: []ModelUsage{claudeModelUsage(model, now)}}
	}
	m := Model{
		Dir: "/home/owner/proj", BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), labelKey: testLabelKey,
		Roster: []RosterSession{
			{Session: "", Agents: []RosterAgent{seat("", "hub", "coordinator", "")}},
			{Session: "alpha", Agents: []RosterAgent{seat("alpha", "alpha-lead", "lead", "sonnet"), seat("alpha", "alpha-1", "coder", "opus")}},
		},
		Stations: []Station{
			{Handle: "hub", State: StationWorking},
			{Session: "alpha", Handle: "alpha-lead", State: StationWorking},
			{Session: "alpha", Handle: "alpha-1", State: StationWorking},
		},
		Usage: &UsageView{Accounts: []AccountUsage{{Workers: []WorkerUsage{
			worker("", "hub", "claude-opus-4-5-20251101"),
			worker("alpha", "alpha-1", "claude-sonnet-4-5-20250929"),
		}}}},
	}
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	if m.TeamPage.Org == nil || m.TeamPage.Org.Root == nil {
		t.Fatalf("fixture built no chart with a coordinator: %+v", m.TeamPage.Org)
	}
	section := teamsSection(t, teamEveryStateHTML(t, m))
	for _, want := range []string{
		`<span class="lead-note">Opus 4.5</span>`,
		`<span class="coder-model">Sonnet 4.5 coder</span>`,
		`<span class="detail-key">Model</span><span class="detail-value">Opus 4.5</span>`,
		`<span class="detail-key">Model</span><span class="detail-value">Opus requested · runs Sonnet 4.5</span>`,
	} {
		if !strings.Contains(section, want) {
			t.Errorf("Teams page lacks %q", want)
		}
	}
	if strings.Contains(section, `<span class="lead-note">model not recorded</span>`) {
		t.Error("the coordinator card says model not recorded while its usage reports a model")
	}
	rows, _ := buildTeamListRows(m, m.TeamPage.Org, nil)
	models := map[string]string{}
	for _, row := range rows {
		models[row.Handle] = row.Model
	}
	if models["hub"] != "Opus 4.5" || models["alpha-1"] != "Opus requested · runs Sonnet 4.5" {
		t.Errorf("List models = %v, want the card's models", models)
	}
}

// The model-change list on the live Teams page names each declared model in
// plain words, and the option value stays the declared alias. A seat that
// reported two models names them in the JSON order. No raw model id is
// visible anywhere on the page.
func TestModelChangeListAndSeatModelsShowNoRawModelID(t *testing.T) {
	const bedrock = "us.anthropic.claude-opus-4-5-20251101-v1:0"
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	recordPath := filepath.Join(root, "extensions", "amq-team", "teams", "alpha.json")
	data, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var record teamlayer.Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record.Coders[0].Model, record.Coders[1].Model = "sonnet", bedrock
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	seat := func(handle, role, model string) RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: handle, Role: role, Model: model}}
	}
	m := Model{
		Dir: "/home/owner/proj", BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), labelKey: testLabelKey,
		Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{seat("alpha-lead", "lead", ""), seat("alpha-1", "coder", "sonnet"), seat("alpha-2", "coder", bedrock)}}},
		Stations: []Station{
			{Session: "alpha", Handle: "alpha-lead", State: StationWorking},
			{Session: "alpha", Handle: "alpha-1", State: StationQuiet},
			{Session: "alpha", Handle: "alpha-2", State: StationQuiet},
		},
		Usage: &UsageView{Accounts: []AccountUsage{{Workers: []WorkerUsage{
			{Session: "alpha", Handle: "alpha-1", Models: []ModelUsage{claudeModelUsage("claude-sonnet-4-5-20250929", now)}},
			{Session: "alpha", Handle: "alpha-2", Models: []ModelUsage{
				claudeModelUsage("claude-haiku-4-5-20251001", now),
				claudeModelUsage("claude-sonnet-4-5-20250929", now),
			}},
		}}}},
	}
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	var page strings.Builder
	if err := writeLiveHTML(&page, m, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	section := teamsSection(t, page.String())
	for _, want := range []string{
		`<option value="` + bedrock + `">Opus 4.5 · Haiku 4.5, Sonnet 4.5</option>`,
		`<option value="sonnet">Sonnet · Sonnet 4.5</option>`,
		`<span class="team-agent-name">alpha-2</span><span class="team-model">Coder · Opus 4.5 requested · runs Haiku 4.5, Sonnet 4.5</span>`,
	} {
		if !strings.Contains(section, want) {
			t.Errorf("live Teams page lacks %q", want)
		}
	}
	text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(section, " ")
	for _, raw := range []string{"claude-", "anthropic.", "-v1:0"} {
		if strings.Contains(text, raw) {
			t.Errorf("live Teams page shows a raw model id part %q", raw)
		}
	}
	var cli strings.Builder
	writeTeam(&cli, m.TeamPage)
	if !strings.Contains(cli.String(), bedrock) {
		t.Errorf("CLI text lost the declared model id:\n%s", cli.String())
	}
}

// A team with two leads shows the mission the coordinator sent: its first
// direct message to one of the leads. A message to a coder is not a mission,
// so a team with no lead shows none. The JSON and the CLI text keep the
// released mission, which needs one recorded lead.
func TestTeamPageShowsAMissionOnlyFromAMessageToALead(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	seat := func(session, handle, role string) RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{Session: session, Handle: handle, Role: role}}
	}
	m := Model{
		Dir: "/home/owner/proj", GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), labelKey: testLabelKey,
		Roster: []RosterSession{
			{Session: "", Agents: []RosterAgent{seat("", "hub", "coordinator")}},
			{Session: "solo", Agents: []RosterAgent{seat("solo", "solo-1", "coder"), seat("solo", "solo-2", "coder")}},
			{Session: "duo", Agents: []RosterAgent{seat("duo", "duo-a", "lead"), seat("duo", "duo-b", "lead"), seat("duo", "duo-1", "coder")}},
		},
	}
	message := func(id, session, from, to, body string, at time.Time) Message {
		return Message{Key: id, ID: id, Session: session, From: from, To: []string{to}, Thread: teamDirectThread(from, to), Body: body, Created: at.Format(time.RFC3339)}
	}
	snapshot := Snapshot{BaseRoot: t.TempDir(), Messages: map[string]Message{
		"m1": message("m1", "solo", "hub", "solo-1", "Ship the parser.", now.Add(-3*time.Hour)),
		"m2": message("m2", "duo", "hub", "duo-1", "Fix the flaky test.", now.Add(-2*time.Hour)),
		"m3": message("m3", "duo", "hub", "duo-b", "Port the queue.", now.Add(-time.Hour)),
	}}
	snapshot.fillTeam(&m)
	section := teamsSection(t, teamEveryStateHTML(t, m))
	if !strings.Contains(section, `<p class="team-quote">Port the queue.</p>`) {
		t.Error("Teams page lacks the mission sent to one of two leads")
	}
	for _, coderMessage := range []string{"Ship the parser.", "Fix the flaky test."} {
		if strings.Contains(section, `<p class="team-quote">`+coderMessage+`</p>`) {
			t.Errorf("Teams page shows the message to a coder %q as a mission", coderMessage)
		}
	}
	if strings.Count(section, "<p>No mission set yet.</p>") != 1 {
		t.Error("the team with no lead does not say No mission set yet")
	}
	for _, team := range m.TeamPage.Sessions {
		if team.Mission != nil || team.Conversation.Mission != nil {
			t.Errorf("team %s gained a JSON mission without one lead", team.Session)
		}
	}
	var text strings.Builder
	writeTeam(&text, m.TeamPage)
	if strings.Contains(text.String(), "The first message from") {
		t.Errorf("CLI text gained a mission without one lead:\n%s", text.String())
	}
}

// A page names a seat's harness by its provider name, and by its key when
// the board has no provider name for it, never by nothing.
func TestPageNamesAHarnessByItsProviderNameElseItsKey(t *testing.T) {
	m := teamEveryStateModel(t)
	for i := range m.Stations {
		switch m.Stations[i].Handle {
		case "alpha-1":
			m.Stations[i].Harness = "claude"
		case "alpha-2":
			m.Stations[i].Harness = "newtool"
		}
	}
	rows, _ := buildTeamListRows(m, m.TeamPage.Org, nil)
	harnesses := map[string]string{}
	for _, row := range rows {
		harnesses[row.Handle] = row.Harness
	}
	if harnesses["alpha-1"] != "Claude" || harnesses["alpha-2"] != "newtool" {
		t.Errorf("List harness names = %v, want Claude and the key newtool", harnesses)
	}
	section := teamsSection(t, teamEveryStateHTML(t, m))
	if !strings.Contains(section, `<span class="cell-sub">Claude, `) || !strings.Contains(section, `<span class="cell-sub">newtool, `) {
		t.Error("the Teams List does not name each harness")
	}
	for _, session := range buildFloorPage(m, m.GeneratedAt, m.FlowCards()).Sessions {
		for _, station := range session.Stations {
			if station.Handle == "alpha-2" && station.Harness != "newtool" {
				t.Errorf("seat plate harness = %q, want the key newtool", station.Harness)
			}
		}
	}
}

// A seat on no team says its state in the page's words in its List panel:
// running, idle, no signal, and the lower-case state name for the others.
func TestNotOnATeamCardsSayTheSeatStateInPageWords(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	states := map[string]StationState{
		"w-working": StationWorking, "w-quiet": StationQuiet, "w-stalled": StationStalled,
		"w-off": StationOff, "w-unmeasured": StationNotMeasured, "w-prompt": StationDialog,
	}
	m := Model{BaseRoot: "/authenticated/base", GeneratedAt: now, PublishedAt: now, Config: DefaultConfig()}
	for handle, state := range states {
		m.Stations = append(m.Stations, Station{Handle: handle, State: state})
	}
	slices.SortFunc(m.Stations, func(a, b Station) int { return strings.Compare(a.Handle, b.Handle) })
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	for handle, word := range map[string]string{
		"w-working": "running", "w-quiet": "idle", "w-stalled": "stalled",
		"w-off": "off", "w-unmeasured": "no signal", "w-prompt": "waits on a prompt",
	} {
		panel := sourceBlock(t, page.String(), `data-org-detail="/`+handle+`"`, "</aside>")
		if want := `<span class="detail-key">State</span><span class="detail-value">` + word + `</span>`; !strings.Contains(panel, want) {
			t.Errorf("%s panel lacks %q", handle, want)
		}
	}
}

// teamChartWithoutCoordinator builds a recorded team with no coordinator
// seat. Its coder alpha-1 asked for Sonnet and has reported no model yet.
func teamChartWithoutCoordinator(t *testing.T) Model {
	t.Helper()
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	recordPath := filepath.Join(root, "extensions", "amq-team", "teams", "alpha.json")
	data, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var record teamlayer.Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record.Coders[0].Model = "sonnet"
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	seat := func(handle, role, model string) RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: handle, Role: role, Model: model}}
	}
	m := Model{
		Dir: "/home/owner/proj", BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), labelKey: testLabelKey,
		Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{seat("alpha-lead", "lead", ""), seat("alpha-1", "coder", "sonnet")}}},
		Stations: []Station{
			{Session: "alpha", Handle: "alpha-lead", State: StationWorking},
			{Session: "alpha", Handle: "alpha-1", State: StationQuiet},
		},
		Usage: &UsageView{Accounts: []AccountUsage{{}}},
	}
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	if m.TeamPage.Org == nil {
		t.Fatal("fixture built no chart")
	}
	return m
}

// A coder card keeps its handle on one line and its model text short. The
// header wraps the model onto its own line instead of squeezing the handle,
// and "requested, not yet reported" stays in the details panel. A handle cut
// to fit the card keeps its full name as the title.
func TestTeamChartCoderCardKeepsTheHandleWholeAndTheModelShort(t *testing.T) {
	section := teamsSection(t, teamEveryStateHTML(t, teamChartWithoutCoordinator(t)))
	for _, want := range []string{
		`<span class="node-handle" title="alpha-1">alpha-1</span><span class="coder-model">Sonnet coder</span>`,
		`<span class="detail-key">Model</span><span class="detail-value">Sonnet requested · not yet reported</span>`,
	} {
		if !strings.Contains(section, want) {
			t.Errorf("Teams page lacks %q", want)
		}
	}
	if strings.Contains(section, `<span class="coder-model">Sonnet requested`) {
		t.Error("the coder card repeats the details panel's long model words")
	}
	for _, rule := range []struct{ selector, name, want string }{
		{".coder-head", "flex-wrap", "wrap"},
		{".coder-head .node-handle", "flex", "none"},
		{".coder-head .node-handle", "white-space", "nowrap"},
		{".coder-head .node-handle", "max-width", "100%"},
		{".coder-model", "white-space", ""},
		{".coder-model", "min-width", "0"},
	} {
		if got := cssCascadeValue(pageCSS, "", rule.selector, rule.name); got != rule.want {
			t.Errorf("%s %s = %q, want %q", rule.selector, rule.name, got, rule.want)
		}
	}
}

// A chart with no coordinator says so once, in plain words. The JSON and the
// CLI text keep the released note.
func TestTeamChartSaysNoCoordinatorYetInPlainWords(t *testing.T) {
	m := teamChartWithoutCoordinator(t)
	if m.TeamPage.Org.Root != nil || m.TeamPage.Org.CoordinatorNote != "no coordinator recorded" {
		t.Fatalf("coordinator = %+v, note = %q", m.TeamPage.Org.Root, m.TeamPage.Org.CoordinatorNote)
	}
	section := teamsSection(t, teamEveryStateHTML(t, m))
	if !strings.Contains(section, `data-team-org-coordinator-note>No coordinator yet.</p>`) || strings.Contains(section, "Coordinator: no coordinator") {
		t.Errorf("the chart does not say No coordinator yet once:\n%s", section)
	}
	var cli strings.Builder
	writeTeamOrg(&cli, m.TeamPage.Org)
	if !strings.Contains(cli.String(), "no coordinator recorded") {
		t.Errorf("CLI text lost the released note:\n%s", cli.String())
	}
}

// modelChangeOptions renders the live Teams page for a recorded team whose
// coder alpha-1 runs sonnet and whose other coders declare models, and
// returns alpha-1's model-change list: each option's alias and its name.
func modelChangeOptions(t *testing.T, declared ...string) [][2]string {
	t.Helper()
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	recordPath := filepath.Join(root, "extensions", "amq-team", "teams", "alpha.json")
	data, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var record teamlayer.Record
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	models := map[string]string{"alpha-1": "sonnet"}
	handles := []string{"alpha-1"}
	record.Coders = record.Coders[:1]
	record.Coders[0].Model = "sonnet"
	for i, model := range declared {
		handle := "alpha-" + strconv.Itoa(i+2)
		models[handle] = model
		handles = append(handles, handle)
		record.Coders = append(record.Coders, teamlayer.Seat{Handle: handle, Program: "pi", Worktree: filepath.Join(root, "repo", handle), Model: model})
	}
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	m := Model{Dir: "/home/owner/proj", BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), labelKey: testLabelKey}
	agents := []RosterAgent{{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-lead", Role: "lead"}}}
	m.Stations = []Station{{Session: "alpha", Handle: "alpha-lead", State: StationWorking}}
	for _, handle := range handles {
		agents = append(agents, RosterAgent{RosterEntry: RosterEntry{Session: "alpha", Handle: handle, Role: "coder", Model: models[handle]}})
		m.Stations = append(m.Stations, Station{Session: "alpha", Handle: handle, State: StationQuiet})
	}
	m.Roster = []RosterSession{{Session: "alpha", Agents: agents}}
	(Snapshot{BaseRoot: root}).fillTeam(&m)
	var page strings.Builder
	if err := writeLiveHTML(&page, m, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	section := teamsSection(t, page.String())
	start := strings.Index(section, `data-handle="alpha-1"`)
	end := strings.Index(section[max(start, 0):], "</select>")
	if start < 0 || end < 0 {
		t.Fatal("alpha-1 has no model-change list")
	}
	var options [][2]string
	for _, option := range regexp.MustCompile(`<option value="([^"]*)">([^<]*)</option>`).FindAllStringSubmatch(section[start:start+end], -1) {
		options = append(options, [2]string{option[1], option[2]})
	}
	return options
}

// The model-change list never offers two choices with the same name. When
// declared models read the same in plain words, each name adds what sets it
// apart: its context size, its cloud or its release date. Names that still
// read the same add every part that sets them apart, such as the Bedrock
// region or the release date, and then the declared alias itself.
func TestModelChangeListTellsApartModelsWithTheSamePlainName(t *testing.T) {
	const bedrock, dated = "us.anthropic.claude-opus-4-5-20251101-v1:0", "claude-opus-4-5-20251101"
	for _, tc := range []struct {
		name     string
		declared []string
		want     map[string]string
	}{
		{"one part sets them apart", []string{"opus", "opus[1m]", bedrock, dated},
			map[string]string{"opus": "Opus", "opus[1m]": "Opus (1M context)", bedrock: "Opus 4.5 (Bedrock)", dated: "Opus 4.5 (2025-11-01)"}},
		{"Bedrock in two regions", []string{bedrock, "eu.anthropic.claude-opus-4-5-20251101-v1:0"},
			map[string]string{bedrock: "Opus 4.5 (Bedrock, US, 2025-11-01)", "eu.anthropic.claude-opus-4-5-20251101-v1:0": "Opus 4.5 (Bedrock, EU, 2025-11-01)"}},
		{"1M context with and without a date", []string{"claude-opus-4-5[1m]", "claude-opus-4-5-20251101[1m]"},
			map[string]string{"claude-opus-4-5[1m]": "Opus 4.5 (1M context)", "claude-opus-4-5-20251101[1m]": "Opus 4.5 (1M context, 2025-11-01)"}},
		{"nothing but the alias sets them apart", []string{"anthropic/claude-opus-4-5", "claude-opus-4-5"},
			map[string]string{"anthropic/claude-opus-4-5": "Opus 4.5 (anthropic/claude-opus-4-5)", "claude-opus-4-5": "Opus 4.5 (claude-opus-4-5)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := modelChangeOptions(t, tc.declared...)
			seen := map[string]bool{}
			for _, option := range options {
				if tc.want[option[0]] != option[1] {
					t.Errorf("option %q reads %q, want %q", option[0], option[1], tc.want[option[0]])
				}
				if seen[option[1]] {
					t.Errorf("two choices read %q", option[1])
				}
				seen[option[1]] = true
			}
			if len(options) != len(tc.want) {
				t.Errorf("alpha-1 offers %d choices, want %d: %v", len(options), len(tc.want), options)
			}
		})
	}
}

// A choice whose team reported the model it names does not repeat that name.
func TestModelChangeChoiceDoesNotRepeatItsOwnName(t *testing.T) {
	model := CoderModel{Alias: "claude-opus-4-5-20251101", ModelIDs: []string{"claude-opus-4-5-20251101", "claude-sonnet-4-5-20250929"}}
	if got := model.pageChoice("Opus 4.5 (2025-11-01)"); got != "Opus 4.5 (2025-11-01) · Sonnet 4.5" {
		t.Fatalf("choice reads %q", got)
	}
}

// claudeModelUsage is one reported model of a Claude seat in the shape
// WithUsage builds it: the harness and one row for each trailing window,
// 5 h then 7 d. The builder dates only the worker's latest response, never
// a model row.
func claudeModelUsage(model string, now time.Time) ModelUsage {
	row := ModelUsage{Model: model, Harness: usage.Claude}
	for _, win := range trailingWindows(now) {
		row.Usage = append(row.Usage, makeUsage(win, usage.Counts{In: 1200, Out: 300}, time.Time{}, false, ""))
	}
	return row
}
