package board

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func TestTeamViewUsesSharedFactsAndVerifiedEvidence(t *testing.T) {
	start := teamTestEntry("start-1", "hub", "captain", 1, "Coordinate verified handoffs")
	start.Subject = "Bootstrap team"
	older := teamTestEntry("report-old", "captain", "hub", 2, "An earlier report")
	latest := teamTestEntry("report-latest", "captain", "hub", 3, "Ready with receipts")
	update := teamTestEntry("update-1", "coder-1", "captain", 4, "Local checks pass <script>not markup</script>")
	waiting := teamTestEntry("question-waiting", "coder-1", "user", 5, "May the demo proceed?")
	waiting.Kind, waiting.Subject = "question", "Is this run ready?"
	answered := teamTestEntry("question-answered", "captain", "user", 6, "Which publish path should I use?")
	answered.Kind, answered.Subject = "question", "Select a publish path"
	answered.NewsBy = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	answer := teamTestEntry("question-answer", "user", "captain", 7, "Use the existing publish path.")
	answer.Kind, answer.Refs = "status", []string{answered.ID}
	discussed := teamTestEntry("question-discuss", "builder-1", "user", 8, "Set a review time.")
	discussed.Kind, discussed.Subject = "question", "Set a review time"
	discussion := teamTestEntry("question-discussion", "user", "builder-1", 9, "Discuss it in the next review.")
	discussion.Kind, discussion.Refs, discussion.Labels = "status", []string{discussed.ID}, []string{"discuss"}
	state := teamEvidenceFixture(t, "alpha", start, older, latest, update, waiting, answered, answer, discussed, discussion)
	writeTeamRecordAt(t, state.BaseRoot, "alpha", filepath.Join(state.BaseRoot, "checkout"), "2026-12-01T09:00:00Z")
	model := state.Project(DefaultConfig(), time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC), "test")
	model.Project = "test" // The declared .amqrc project name.
	model.Roster = []RosterSession{{Session: "alpha", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-1", Harness: "pi", Role: "coder", Cwd: "/srv/work"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "builder-1", Harness: "claude", Role: "builder", Model: "provider/builder-model"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "captain", Harness: "pi", Role: "lead", Cwd: "/known/home/team", Model: "provider/declared"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "hub", Harness: "claude", Role: "coordinator"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "user", Human: true, Role: "coordinator"}},
	}}}
	model.Stations = []Station{
		{Session: "alpha", Handle: "coder-1", State: StationQuiet},
		{Session: "alpha", Handle: "captain", State: StationUnknown, HookActivity: &presence.HookActivity{State: "running", ObservedAt: "2026-12-08T19:58:00Z", SessionID: "session-alpha"}},
	}
	t.Setenv("HOME", "/known/home")
	spec, err := SelectView(context.Background(), "team", state, &model, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(model.TeamPage.Sessions) != 1 {
		t.Fatalf("Team groups = %+v", model.TeamPage.Sessions)
	}
	team := model.TeamPage.Sessions[0]
	if len(team.Agents) != 3 || team.Agents[0].Handle != "captain" || team.Agents[1].Handle != "coder-1" || team.Agents[2].Handle != "builder-1" || team.LeadSession == nil {
		t.Fatalf("declared agents = %+v", team.Agents)
	}
	if team.Agents[2].RoleLabel != "Coder" || team.Agents[2].State != "off" {
		t.Fatalf("shared seat classification = %+v", team.Agents[2])
	}
	if team.Mission == nil || team.Mission.Text != "Bootstrap team" || team.Created != "2026-12-01T09:00:00Z" || team.RecordReadError || team.Repo != "checkout" {
		t.Fatalf("derived facts = %+v", team)
	}
	if team.Conversation.Coordinator != "hub" || team.Conversation.CoordinatorStatus != "recorded" || team.Conversation.Lead != "captain" || team.OwnerSendSession != "alpha" || team.OwnerSendHandle != "captain" {
		t.Fatalf("routing identities = %+v", team.Conversation)
	}
	if len(team.Conversation.Questions) != 3 || team.Conversation.Questions[0].State != "open" || team.Conversation.Questions[1].State != "answered" || team.Conversation.Questions[2].State != "discuss" || team.Conversation.Questions[2].StateLabel != "Marked to discuss" {
		t.Fatalf("owner questions = %+v", team.Conversation.Questions)
	}
	if !team.Conversation.Questions[0].Waiting || team.Conversation.Questions[0].Title != "Is this run ready?" || team.Conversation.Questions[1].Waiting || !team.Conversation.Questions[2].Waiting || !team.Conversation.WaitingForOwner {
		t.Fatalf("question state = %+v", team.Conversation.Questions)
	}
	if team.Agents[2].Waiting == nil || team.Agents[2].Waiting[0].StateLabel != "Marked to discuss" {
		t.Fatalf("discussion state = %+v", team.Agents[2].Waiting)
	}
	if team.Conversation.LastReport == nil || team.Conversation.LastReport.Message.Body != latest.Body {
		t.Fatalf("verified last report = %+v", team.Conversation.LastReport)
	}
	if team.Agents[0].Directory != "team" || team.Agents[0].State != "unknown" || team.Agents[0].Activity == nil || team.Agents[0].Activity.State != "running" {
		t.Fatalf("Floor and activity were conflated: %+v", team.Agents[0])
	}
	if team.Agents[1].Directory != "work" || team.Agents[1].Model != "" {
		t.Fatalf("unavailable facts were inferred: %+v", team.Agents[1])
	}
	machine, err := json.Marshal(spec.JSONFields(model))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{state.BaseRoot, "/known/home", "RoleLabel", "StateWord", "BadgeClass"} {
		if bytes.Contains(machine, []byte(leaked)) {
			t.Errorf("machine projection exposes %q", leaked)
		}
	}
	for _, expected := range []string{`"view":"team"`, `"role":"lead"`, `"repo":"checkout"`, `"activity":{"state":"running"`, `"created":"2026-12-08T12:03:00Z"`, `"state":"answered"`, `"state":"discuss"`, `"role":"builder"`, `"from_session":"alpha"`} {
		if !strings.Contains(string(machine), expected) {
			t.Errorf("machine projection lacks %s", expected)
		}
	}
	var html bytes.Buffer
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	// This fixture has no native observation, so the requested label is intentional.
	for _, expected := range []string{"id=\"team/alpha\"", "The first message from the coordinator,", "Bootstrap team", "Ready with receipts", "Local checks pass &lt;script&gt;not markup&lt;/script&gt;", "Coder · builder-model requested · not yet reported", "Is this run ready?", "Set a review time", "Marked to discuss", "<a href=\"#inbox\">Answer in the Inbox</a>", `<div class="team-agent-side"><span class="org-chip s-waits">`} {
		if !strings.Contains(html.String(), expected) {
			t.Errorf("Team HTML lacks %q", expected)
		}
	}
	if strings.Contains(html.String(), "Local checks pass <script>") {
		t.Fatal("message text was interpreted as markup")
	}
	if strings.Contains(html.String(), "No mission set yet.") {
		t.Fatal("a team with a mission says it has none")
	}
	if strings.Contains(html.String(), "Model not recorded") || strings.Contains(html.String(), "Folder not recorded") {
		t.Fatal("missing launch facts must not add unsupported placeholder labels")
	}
	var text strings.Builder
	if err := spec.WriteText(&text, model); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"== Team ==", "team lead captain", "Mission: not in the team record", "The first message from the lead,", "Bootstrap team", "Last report: Ready with receipts", "Is this run ready? · Waits for you", "Select a publish path · Answered", "Set a review time · Marked to discuss"} {
		if !strings.Contains(text.String(), expected) {
			t.Errorf("Team text lacks %q", expected)
		}
	}
}

func TestTeamReadErrorsKeepTheirOwnSourcesAndHidePaths(t *testing.T) {
	const root, home = "/srv/demo-project", "/srv/demo-home"
	sources := []SourceView{
		{Name: "amq", Status: StatusDegraded, Detail: "owner read failed under " + root},
		{Name: "amq-history", Status: StatusDegraded, Detail: "message read failed under " + home},
		{Name: "amq", Status: StatusUnavailable, Detail: "tool not on PATH"},
		{Name: "another-source", Status: StatusDegraded, Detail: "unrelated failure"},
	}
	var page TeamSessionPage
	fillTeamReadErrors(&page, sources, true, root, home)
	if len(page.QuestionErrors) != 1 || page.QuestionErrors[0] != "owner read failed under [project root]" {
		t.Fatalf("question errors = %q", page.QuestionErrors)
	}
	if len(page.ThreadErrors) != 2 || page.ThreadErrors[0] != "message read failed under ~" || page.ThreadErrors[1] != "message evidence could not be verified" {
		t.Fatalf("thread errors = %q", page.ThreadErrors)
	}
	if len(page.PresenceErrors) != 1 || page.PresenceErrors[0] != "owner read failed under [project root]" {
		t.Fatalf("presence errors = %q", page.PresenceErrors)
	}
}

func TestTeamWithoutLeadKeepsCoderAndDeclaresNoTeamLead(t *testing.T) {
	root := t.TempDir()
	initTeamRecordRoot(t, root)
	model := Model{Project: "field-demo", Roster: []RosterSession{
		{Session: "", Agents: []RosterAgent{{RosterEntry: RosterEntry{Handle: "coordinator", Role: "coordinator"}}}},
		{Session: "alpha", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "alpha", Handle: "builder", Role: "builder", Model: "provider/demo"}}}},
	}}
	writeLaunchedTeamTicketsForModel(t, root, model)
	(Snapshot{BaseRoot: root}).fillTeam(&model)
	if len(model.TeamPage.Sessions) != 1 {
		t.Fatalf("Team groups = %+v", model.TeamPage)
	}
	team := model.TeamPage.Sessions[0]
	if len(team.Agents) != 1 || team.Agents[0].RoleLabel != "Coder" || team.LeadSession != nil || team.OwnerSendSession != "" || team.OwnerSendHandle != "" {
		t.Fatalf("team without a lead = %+v", team)
	}
	if len(team.Conversation.Threads) != 1 || team.Conversation.Threads[0].ID != "p2p/builder__coordinator" {
		t.Fatalf("connections without a lead = %+v", team.Conversation.Threads)
	}
	facts := teamSessionFacts(team)
	if !strings.Contains(facts, "no team lead declared") || strings.Contains(facts, "general lead") {
		t.Fatalf("header facts = %q", facts)
	}
	org := buildTeamOrg(model)
	if org == nil || len(org.Teams) != 1 || org.Teams[0].LeadNote != "no lead recorded" {
		t.Fatalf("launched team without a lead = %+v", org)
	}
}

func TestTeamKeepsAnExistingStationWithNoReadingUnknown(t *testing.T) {
	roster := []RosterSession{{Session: "alpha", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "alpha", Handle: "builder"}}}}}
	for _, test := range []struct {
		name     string
		roster   []RosterSession
		stations []Station
	}{
		{name: "rostered seat", roster: roster, stations: []Station{{Session: "alpha", Handle: "builder"}}},
		{name: "unpaired station", stations: []Station{{Session: "alpha", Handle: "observer"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			view := readTeam(test.roster, test.stations, nil)
			if len(view.Sessions) != 0 || len(view.NotOnTeam) != 1 || view.NotOnTeam[0].State != StationUnknown {
				t.Fatalf("an existing station without a reading = %+v", view)
			}
		})
	}
}

func TestTeamRepoLabelPrefersTheDeclaredProjectName(t *testing.T) {
	for _, test := range []struct{ name, project, root, want string }{
		{name: "declared name", project: "team-demo", root: "/work/another-name", want: "team-demo"},
		{name: "root folder", root: "/work/team-demo", want: "team-demo"},
		{name: "missing root", want: ""},
		{name: "filesystem root", root: "/", want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := teamRepoLabel(test.project, test.root); got != test.want {
				t.Fatalf("repo name = %q, want %q", got, test.want)
			}
		})
	}
}
