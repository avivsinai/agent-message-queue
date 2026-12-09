package board

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func TestTeamViewUsesSharedFactsAndVerifiedEvidence(t *testing.T) {
	older := teamTestEntry("report-old", "captain", "hub", 2, "An earlier report")
	latest := teamTestEntry("report-latest", "captain", "hub", 3, "Ready with receipts")
	update := teamTestEntry("update-1", "coder-1", "captain", 4, "Local checks pass <script>not markup</script>")
	state := teamEvidenceFixture(t, "alpha", older, latest, update)
	writeTeamMissionAt(t, state.BaseRoot, "alpha", `{"schema_version":1,"session":"alpha","mission":"Coordinate verified handoffs","updated_at":"2026-12-08T19:00:00Z"}`)
	model := state.Project(DefaultConfig(), time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC), "test")
	model.Roster = []RosterSession{{Session: "alpha", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-1", Harness: "pi", Role: "coder", Cwd: "/srv/work"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "captain", Harness: "pi", Role: "lead", Cwd: "/known/home/team", Model: "provider/declared"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "hub", Harness: "claude", Role: "coordinator"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "user", Human: true, Role: "coordinator"}},
	}}}
	model.Stations = []Station{
		{Session: "alpha", Handle: "coder-1", State: StationQuiet},
		{Session: "alpha", Handle: "captain", State: StationUnknown, HookActivity: &presence.HookActivity{State: "running", ObservedAt: "2026-12-08T19:58:00Z", SessionID: "session-alpha"}},
	}
	t.Setenv("HOME", "/known/home")
	spec, err := SelectView("team", state, &model, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(model.TeamPage.Sessions) != 1 {
		t.Fatalf("Team groups = %+v", model.TeamPage.Sessions)
	}
	team := model.TeamPage.Sessions[0]
	if len(team.Agents) != 2 || team.Agents[0].Handle != "captain" || team.LeadSession == nil {
		t.Fatalf("declared agents = %+v", team.Agents)
	}
	if team.Mission.Text != "Coordinate verified handoffs" || team.Mission.ReadError {
		t.Fatalf("Mission = %+v", team.Mission)
	}
	if team.Conversation.Coordinator != "hub" || team.Conversation.CoordinatorStatus != "recorded" || team.Conversation.Lead != "captain" {
		t.Fatalf("routing identities = %+v", team.Conversation)
	}
	if team.Conversation.LastReport == nil || team.Conversation.LastReport.Message.Body != latest.Body {
		t.Fatalf("verified last report = %+v", team.Conversation.LastReport)
	}
	if team.Agents[0].Directory != "~/team" || team.Agents[0].State != "unknown" || team.Agents[0].Activity == nil || team.Agents[0].Activity.State != "running" {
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
	for _, expected := range []string{`"view":"team"`, `"role":"lead"`, `"activity":{"state":"running"`, `"created":"2026-12-08T12:03:00Z"`} {
		if !strings.Contains(string(machine), expected) {
			t.Errorf("machine projection lacks %s", expected)
		}
	}
	var html bytes.Buffer
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"id=\"team--alpha\"", "Coordinate verified handoffs", "Ready with receipts", "Local checks pass &lt;script&gt;not markup&lt;/script&gt;", "Activity running"} {
		if !strings.Contains(html.String(), expected) {
			t.Errorf("Team HTML lacks %q", expected)
		}
	}
	if strings.Contains(html.String(), "Local checks pass <script>") {
		t.Fatal("message text was interpreted as markup")
	}
	if strings.Contains(html.String(), "Model not recorded") || strings.Contains(html.String(), "Folder not recorded") {
		t.Fatal("missing launch facts must not add unsupported placeholder labels")
	}
	var text strings.Builder
	if err := spec.WriteText(&text, model); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"== Team ==", "General lead hub", "Mission: Coordinate verified handoffs", "Last report: Ready with receipts"} {
		if !strings.Contains(text.String(), expected) {
			t.Errorf("Team text lacks %q", expected)
		}
	}
}
