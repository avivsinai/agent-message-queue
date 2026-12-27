package board

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestDeclaredModelLabelRules(t *testing.T) {
	const q80 = "qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"
	const q79 = "qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq"
	observed := func(model string) *ObservedModel { return &ObservedModel{Model: model} }
	for _, test := range []struct {
		name       string
		declared   string
		observed   *ObservedModel
		unreadable bool
		usageState string
		want       string
	}{
		{name: "declared only", declared: "opus", want: "opus requested · not yet reported"},
		{name: "declared and observed equal", declared: " opus ", observed: observed("claude-opus-4-6"), want: "opus"},
		{name: "declared and observed differ", declared: "opus", observed: observed("sonnet"), want: "opus requested · running sonnet"},
		{name: "compare before cap", declared: q80 + "-alpha", observed: observed(q80 + "-bravo"), want: q79 + "… requested · running " + q79 + "…"},
		{name: "record unreadable", declared: "opus", observed: observed("sonnet"), unreadable: true, want: "opus"},
		{name: "observation without declaration", observed: observed("sonnet"), want: "sonnet"},
		{name: "neither declaration nor observation", want: ""},
		{name: "usage off", declared: "opus", usageState: UsageOff, want: "opus"},
	} {
		t.Run(test.name, func(t *testing.T) {
			page := TeamSessionPage{RecordReadError: test.unreadable, Agents: []teamAgentFace{{Model: test.declared, ObservedModel: test.observed}}}
			updateSeatModelLabels(&page, test.usageState)
			if got := page.Agents[0].modelDisplay; got != test.want {
				t.Fatalf("model label = %q, want %q", got, test.want)
			}
		})
	}
}

func TestTeamOrgModelLabelUsesObservationWithoutDeclaration(t *testing.T) {
	page := TeamSessionPage{Session: "alpha", Agents: []teamAgentFace{{
		Handle: "coder", Role: "coder", ObservedModel: &ObservedModel{Model: "claude-opus-5-5"},
	}}}
	updateSeatModelLabels(&page, "")
	org := buildTeamOrg(Model{TeamPage: TeamViewPage{Sessions: []TeamSessionPage{page}}})
	if org == nil || len(org.Teams) != 1 || len(org.Teams[0].Coders) != 1 {
		t.Fatalf("chart coder is missing: %+v", org)
	}
	coder := org.Teams[0].Coders[0]
	// Review finding: user report on the v0.288.0 board: a chart card said "model not recorded" while Details showed the seat's observed model.
	if coder.Model != "" {
		t.Fatalf("chart model = %q, want empty without a declaration", coder.Model)
	}
	if got, want := coder.ModelLabel, "claude-opus-5-5"; got != want {
		t.Fatalf("chart model label = %q, want observed model %q", got, want)
	}
	// Review finding: PR #2837 review item 6: static Team and List views drop the observed model label.
	rows, _ := buildTeamListRows(Model{}, org, nil)
	if len(rows) != 1 || rows[0].Model != "Opus 5.5" {
		t.Errorf("List model label = %+v, want observed model", rows)
	}
	var html strings.Builder
	m := Model{TeamPage: TeamViewPage{Sessions: []TeamSessionPage{page}, Org: org}}
	if err := WriteHTML(&html, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html.String(), `<span class="coder-model">Opus 5.5 coder</span>`) {
		t.Error("static Team chart drops the observed model label")
	}
	if !strings.Contains(html.String(), `<span class="detail-key">Model</span><span class="detail-value">Opus 5.5</span>`) {
		t.Error("static coder details drop the observed model label")
	}
}

// Review finding: PR #2837: the coordinator card said "model not recorded" for an observed coordinator, because Team sessions never list the coordinator.
func TestTeamOrgCoordinatorUsesObservedModel(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	hub := RosterEntry{Session: "alpha", Handle: "hub", Role: "coordinator", StartedAt: at.Add(-time.Hour)}
	snapshot := Snapshot{BaseRoot: root, ModelObservations: []usage.ModelObservation{{
		Session: "alpha", Handle: "hub", Harness: usage.Claude, ConversationID: "native-1", At: at.Add(-time.Minute), Model: "claude-opus-5-5",
	}}, Input: Input{Results: []NamedResult{{Result: Result{
		Status: StatusOK, ObservedAt: at, Roster: []RosterEntry{hub},
		AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "alpha"}}, Conversations: []Conversation{{
			Session: "alpha", Handle: "hub", Provider: usage.Claude, ID: "native-1", State: "ready",
		}}},
	}}}}}
	// A coordinator in the base root says "base root" as its session in its
	// details, never an empty session; one in a named session shows that name.
	for _, test := range []struct{ name, session, want string }{
		{name: "named session", session: "alpha", want: "alpha"},
		{name: "base root", session: "", want: "base root"},
	} {
		t.Run(test.name, func(t *testing.T) {
			hub.Session = test.session
			snapshot.ModelObservations[0].Session = test.session
			snapshot.Input.Results[0].Result.AMQ.Conversations[0].Session = test.session
			snapshot.Input.Results[0].Result.AMQ.Sessions[0].Name = test.session
			snapshot.Input.Results[0].Result.Roster[0].Session = test.session
			m := Model{BaseRoot: root, GeneratedAt: at, Config: DefaultConfig(), Roster: []RosterSession{{Session: test.session, Agents: []RosterAgent{{RosterEntry: hub}}}}}
			snapshot.fillTeam(&m)
			if m.TeamPage.Org == nil || m.TeamPage.Org.Root == nil {
				t.Fatalf("coordinator is missing: %+v", m.TeamPage.Org)
			}
			if root := m.TeamPage.Org.Root; root.Model != "" || root.ModelLabel != "claude-opus-5-5" {
				t.Errorf("coordinator model = %q, label = %q, want only the observed label", root.Model, root.ModelLabel)
			}
			var html strings.Builder
			if err := WriteHTML(&html, m, ""); err != nil {
				t.Fatal(err)
			}
			page := html.String()
			if !strings.Contains(page, `<span class="lead-note">Opus 5.5</span>`) {
				t.Error("static coordinator card drops the observed model label")
			}
			for _, want := range []string{
				`<div class="detail-kicker">Head of the fleet</div><h2 class="detail-name">hub</h2>`,
				`<span class="detail-key">Model</span><span class="detail-value">Opus 5.5</span>`,
				`<span class="detail-key">AMQ session</span><span class="detail-value">` + test.want + `</span>`,
			} {
				if !strings.Contains(page, want) {
					t.Errorf("static Coordinator details lack %s", want)
				}
			}
		})
	}
}

func TestTeamModelLabelsShareTextAndHTML(t *testing.T) {
	model := Model{Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-lead", Role: "lead", Model: "opus"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-1", Role: "coder", Model: "sonnet"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "alpha-review", Role: "consultant", Model: "gpt-5.2\u202e"}},
	}}}}
	snapshot := Snapshot{BaseRoot: t.TempDir()}
	snapshot.fillTeam(&model)
	var text strings.Builder
	writeTeam(&text, model.TeamPage)
	for _, want := range []string{
		"alpha-lead · Team lead · opus requested · not yet reported · off",
		"alpha-1 · Coder · sonnet requested · not yet reported · off",
		"alpha-review · Consultant · gpt-5.2? requested · not yet reported · off",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("Team text lacks %q:\n%s", want, text.String())
		}
	}
	// The page says the same labels with the model in plain words.
	var html bytes.Buffer
	if err := WriteHTML(&html, model, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<span class="team-agent-name">alpha-lead</span><span class="team-model">Team lead · Opus requested · not yet reported</span>`,
		`<span class="team-agent-name">alpha-1</span><span class="team-model">Coder · Sonnet requested · not yet reported</span>`,
		`<span class="team-agent-name">alpha-review</span><span class="team-model">Consultant · gpt-5.2? requested · not yet reported</span>`,
	} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("Team HTML lacks %q", want)
		}
	}
	model.UsageState = UsageOff
	snapshot.prepareCoders(&model)
	if got := model.Coders.Rows[0].modelDisplay; got != "sonnet" {
		t.Fatalf("usage-off Coders label = %q", got)
	}
}

func TestUnreadableRecordUsesLiteralRosterFallback(t *testing.T) {
	root := t.TempDir()
	initTeamRecordRoot(t, root)
	teams := filepath.Join(root, "extensions", "amq-team", "teams")
	if err := os.MkdirAll(teams, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(teams, "alpha.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := RosterEntry{Session: "alpha", Handle: "alpha-1", Role: "coder", Model: "roster-old\x1b[2J\x07"}
	model := Model{Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{{RosterEntry: entry}}}}}
	snapshot := Snapshot{BaseRoot: root}
	snapshot.prepareCoders(&model)
	snapshot.fillTeam(&model)
	agent := model.TeamPage.Sessions[0].Agents[0]
	if agent.modelDisplay != "roster-old?[2J?" || agent.Model != entry.Model {
		t.Fatalf("Team fallback = %+v", agent)
	}
	if len(model.Coders.Rows) != 1 || model.Coders.Rows[0].modelDisplay != "roster-old?[2J?" {
		t.Fatalf("Coders fallback = %+v", model.Coders.Rows)
	}
	if len(model.Coders.ReadNotes) != 1 || model.Coders.ReadNotes[0] != teamRecordFallbackNote {
		t.Fatalf("Coders notes = %v", model.Coders.ReadNotes)
	}
	var text strings.Builder
	writeTeam(&text, model.TeamPage)
	writeCoders(&text, *model.Coders)
	var html bytes.Buffer
	if err := writeLiveHTML(&html, model, "fixture-authority", ""); err != nil {
		t.Fatal(err)
	}
	teamHTML := html.String()
	if start := strings.Index(teamHTML, `id="team/alpha"`); start >= 0 {
		teamHTML = teamHTML[start:]
	}
	for face, output := range map[string]string{"text": text.String(), "html": teamHTML} {
		if !strings.Contains(output, teamRecordFallbackNote) || strings.ContainsAny(output, "\x1b\x07") {
			t.Errorf("%s fallback is not clean and explicit", face)
		}
	}
}
