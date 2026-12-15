package board

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestDeclaredModelLabelRules(t *testing.T) {
	observed := func(model string) *ObservedModel { return &ObservedModel{Model: model} }
	for _, test := range []struct {
		name       string
		declared   string
		observed   *ObservedModel
		unreadable bool
		want       string
	}{
		{name: "declared only", declared: "opus", want: "opus requested · not yet reported"},
		{name: "declared and observed equal", declared: " opus ", observed: observed("claude-opus-4-6"), want: "opus"},
		{name: "declared and observed differ", declared: "opus", observed: observed("sonnet"), want: "opus requested · running sonnet"},
		{name: "blank observation", declared: "opus", observed: observed(" \t\n"), want: "opus requested · not yet reported"},
		{name: "record unreadable", declared: "opus", observed: observed("sonnet"), unreadable: true, want: "opus"},
		{name: "observation without declaration", observed: observed("sonnet"), want: "sonnet"},
		{name: "neither declaration nor observation", want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			page := TeamSessionPage{RecordReadError: test.unreadable, Agents: []teamAgentFace{{
				Model: test.declared, ObservedModel: test.observed,
			}}}
			updateSeatModelLabels(&page)
			if got := page.Agents[0].ModelDisplay; got != test.want {
				t.Fatalf("ModelDisplay = %q, want %q", got, test.want)
			}
		})
	}
}

func TestModelLabelTextIsCleanAndRuneSafe(t *testing.T) {
	got := modelLabelText("  " + strings.Repeat("界", 40) + "\n" + strings.Repeat("界", 40) + "x")
	if !strings.HasSuffix(got, "…") || utf8.RuneCountInString(got) != modelLabelTextLimit {
		t.Fatalf("capped label has %d runes: %q", utf8.RuneCountInString(got), got)
	}
	if strings.ContainsAny(got, "\n\r\x1b") {
		t.Fatalf("capped label retains control text: %q", got)
	}
}

func TestDeclaredModelLabelSharesTextFaces(t *testing.T) {
	observed := &ObservedModel{Model: "sonnet"}
	label := DeclaredModelLabel("opus", observed)
	coder := CoderRow{ModelAlias: "opus", ModelDisplay: label, ObservedModel: observed}
	if got := coderModelText(coder); !strings.Contains(got, "opus requested · running sonnet") {
		t.Fatalf("coder text = %q", got)
	}
	for _, role := range []string{"lead", "coder", "consultant"} {
		agent := teamAgentFace{Role: role, RoleLabel: teamRoleLabel(role), Model: "opus", ModelDisplay: label}
		if got := teamRoleLine(agent); !strings.Contains(got, "opus requested · running sonnet") {
			t.Fatalf("%s role line = %q", role, got)
		}
	}
	if got := coderModelText(CoderRow{}); !strings.HasPrefix(got, coderNotSet+" / ") {
		t.Fatalf("empty coder text = %q", got)
	}
}

func TestTeamDeclaredModelLabelsCleanEverySeatWithoutDerivedJSON(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	hostile := strings.Repeat("x", 512) + "\x1b[2J\x07"
	model := Model{GeneratedAt: at, Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-lead", Role: "lead", Model: hostile}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-1", Role: "coder", Model: hostile}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-review", Role: "consultant", Model: hostile}},
	}}}}
	(Snapshot{BaseRoot: t.TempDir()}).fillTeam(&model)
	expected := modelLabelText(hostile) + " requested · not yet reported"
	for _, agent := range model.TeamPage.Sessions[0].Agents {
		if agent.ModelDisplay != expected {
			t.Errorf("%s display = %q, want %q", agent.Handle, agent.ModelDisplay, expected)
		}
		if agent.Model != hostile {
			t.Errorf("%s raw declaration changed", agent.Handle)
		}
	}
	var html bytes.Buffer
	if err := writeLiveHTML(&html, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	writeTeam(&text, model.TeamPage)
	machine, err := json.Marshal(teamViewFields(model))
	if err != nil {
		t.Fatal(err)
	}
	for face, output := range map[string]string{"html": html.String(), "text": text.String()} {
		if !strings.Contains(output, expected) {
			t.Errorf("%s lacks the cleaned declaration label", face)
		}
		if strings.ContainsAny(output, "\x1b\x07") {
			t.Errorf("%s exposed terminal controls", face)
		}
	}
	if strings.Contains(string(machine), "model_display") || strings.Contains(string(machine), expected) {
		t.Fatalf("Team JSON contains a derived display label: %s", machine)
	}
}

func TestUnreadableTeamRecordUsesPlainRosterFallbackWithoutDerivedJSON(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	root := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	teams := filepath.Join(root, "extensions", "amq-team", "teams")
	if err := os.MkdirAll(teams, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(teams, "alpha.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	rosterModel := "roster-old\x1b[2J\x07"
	entries := []RosterEntry{
		{Session: "alpha", Handle: "alpha-lead", Role: "lead", Model: rosterModel, StartedAt: at.Add(-time.Hour)},
		{Session: "alpha", Handle: "alpha-1", Role: "coder", Model: rosterModel, StartedAt: at.Add(-time.Hour)},
	}
	model := Model{GeneratedAt: at, Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{{RosterEntry: entries[0]}, {RosterEntry: entries[1]}}}}}
	snapshot := Snapshot{BaseRoot: root, Input: Input{Results: []NamedResult{{Result: Result{
		Roster: entries,
		AMQ: &AMQContext{Conversations: []Conversation{
			{Session: "alpha", Handle: "alpha-lead", Provider: usage.Pi, ID: "native-lead", State: "ready"},
			{Session: "alpha", Handle: "alpha-1", Provider: usage.Pi, ID: "native-one", State: "ready"},
		}},
	}}}}, ModelObservations: []usage.ModelObservation{
		{Session: "alpha", Handle: "alpha-lead", Harness: usage.Pi, ConversationID: "native-lead", At: at.Add(-time.Minute), Model: "native-running"},
		{Session: "alpha", Handle: "alpha-1", Harness: usage.Pi, ConversationID: "native-one", At: at.Add(-time.Minute), Model: "native-running"},
	}}
	snapshot.prepareCoders(&model)
	snapshot.fillTeam(&model)
	session := model.TeamPage.Sessions[0]
	if !session.RecordReadError || session.RecordReadNote != teamRecordFallbackNote {
		t.Fatalf("Team read note = %+v", session)
	}
	for _, agent := range session.Agents {
		if agent.Model != rosterModel || agent.ObservedModel == nil || agent.ModelDisplay != modelLabelText(rosterModel) {
			t.Errorf("Team fallback for %s = %+v", agent.Handle, agent)
		}
	}
	if model.Coders == nil || len(model.Coders.Rows) != 1 || model.Coders.Rows[0].ModelDisplay != modelLabelText(rosterModel) {
		t.Fatalf("Coders fallback = %+v", model.Coders)
	}
	var html bytes.Buffer
	if err := writeLiveHTML(&html, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	var teamText strings.Builder
	writeTeam(&teamText, model.TeamPage)
	teamJSON, err := json.Marshal(teamViewFields(model))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(teamJSON), "model_display") || strings.Contains(string(teamJSON), "record_read_note") || strings.Contains(string(teamJSON), teamRecordFallbackNote) {
		t.Fatalf("Team JSON contains derived fallback presentation: %s", teamJSON)
	}
	teamHTML := html.String()
	if start := strings.Index(teamHTML, `id="team/alpha"`); start >= 0 {
		teamHTML = teamHTML[start:]
	}
	for face, output := range map[string]string{"html": teamHTML, "text": teamText.String()} {
		if !strings.Contains(output, teamRecordFallbackNote) {
			t.Errorf("Team %s lacks the fallback read note", face)
		}
		if strings.ContainsAny(output, "\x1b\x07") {
			t.Errorf("Team %s exposed raw fallback controls", face)
		}
	}
	var codersText strings.Builder
	writeCoders(&codersText, *model.Coders)
	codersJSON, err := json.Marshal(model.Coders)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), `<span class="coders-alias">`+modelLabelText(rosterModel)+`</span>`) {
		t.Errorf("Coders HTML exposed a raw or requested fallback label")
	}
	if !strings.Contains(codersText.String(), teamRecordFallbackNote) || !strings.Contains(string(codersJSON), teamRecordFallbackNote) {
		t.Errorf("Coders text/JSON lacks the fallback note: notes=%v", model.Coders.ReadNotes)
	}
}
