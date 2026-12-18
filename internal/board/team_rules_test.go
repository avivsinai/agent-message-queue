package board

import (
	"strings"
	"testing"
	"time"
)

func TestTeamFactsExcludeNonCodersAndDoNotInferLeadFromHandles(t *testing.T) {
	faces := teamAgentFaces([]TeamSeat{
		{Handle: "declared", Role: "lead"},
		{Handle: "coordinator", Role: "coordinator"},
		{Handle: "advisor", Role: "consultant"},
		{Handle: "unpaired", Role: ""},
		{Handle: "helper-lead", Role: "builder"},
	}, time.Now(), time.Hour)
	if teamCoderCount(faces) != 1 {
		t.Fatalf("lead, coordinator and missing-role seats changed coder count: %+v", faces)
	}
	for _, agent := range faces[:4] {
		if teamCoder(agent.Role) || agent.RoleLabel == "Coder" {
			t.Fatalf("non-coder was labelled coder: %+v", agent)
		}
	}
	if faces[2].RoleLabel != "Consultant" {
		t.Fatalf("consultant label = %q", faces[2].RoleLabel)
	}
	consultant := CoderRow{Role: "consultant", TeamLead: "declared", ModelChoices: []string{}}
	coder := CoderRow{Role: "coder", TeamLead: "declared", ModelChoices: []string{}}
	if consultant.CanChangeModel() || !coder.CanChangeModel() {
		t.Fatalf("model action roles: consultant = %v, coder = %v", consultant.CanChangeModel(), coder.CanChangeModel())
	}
	model := Model{Roster: []RosterSession{{Session: "alpha", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "declared", Role: "lead"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "helper-lead", Role: "builder"}},
	}}}}
	root := t.TempDir()
	initTeamRecordRoot(t, root)
	(Snapshot{BaseRoot: root}).fillTeam(&model)
	if len(model.TeamPage.Sessions) != 1 {
		t.Fatalf("declared team was lost: %+v", model.TeamPage)
	}
	team := model.TeamPage.Sessions[0]
	if team.Conversation.Lead != "declared" || team.LeadSession == nil || team.LeadSession.Handle != "declared" || team.Agents[1].RoleLabel != "Coder" || team.OwnerSendHandle != "declared" {
		t.Fatalf("handle suffix replaced declared roles: %+v", team)
	}
}

func TestTeamDisplayLabelsKeepSourceStates(t *testing.T) {
	if got := teamAgentFaces([]TeamSeat{{State: StationQuiet}, {State: StationWorking}, {State: StationUnknown}}, time.Now(), time.Hour); got[0].StateWord != "idle" || got[1].StateWord != "running" || got[2].StateWord != "unknown" {
		t.Fatalf("display changed the state meaning: %+v", got)
	}
}

func TestTeamHeaderKeepsTheDeclaredLeadState(t *testing.T) {
	lead := teamAgentFace{Handle: "lead", Role: "lead", State: string(StationQuiet), StateWord: StationQuiet.Title(), Glyph: StationQuiet.Glyph()}
	state := teamSessionState(TeamSessionPage{LeadSession: &lead})
	if state.State != string(StationQuiet) || state.StateWord != StationQuiet.Title() {
		t.Fatalf("declared lead state was lost: %+v", state)
	}
}

func TestOffTeamStationWithoutReadingIsUnknown(t *testing.T) {
	view := readTeam(
		[]RosterSession{{Session: "", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "", Handle: "unpaired"}}}}},
		[]Station{{Session: "", Handle: "unpaired"}}, nil,
	)
	if len(view.NotOnTeam) != 1 || view.NotOnTeam[0].State != StationUnknown {
		t.Fatalf("existing Station without a reading was not unknown: %+v", view.NotOnTeam)
	}
}

func TestTeamTextRendersMessageBodyLineByLine(t *testing.T) {
	message := TeamChatMessage{From: "coder", To: []string{"lead"}, Created: "2026-12-08T12:00:00Z", Kind: "status", Body: "first line\nsecond line"}
	view := TeamViewPage{Sessions: []TeamSessionPage{{
		ID: "team/alpha", Name: "alpha", Agents: []teamAgentFace{},
		Conversation: TeamConversation{Messages: []TeamChatMessage{}, Threads: []TeamThread{}},
	}}}
	view.Sessions[0].Conversation.events = []TeamTimelineEntry{{Message: &message}}
	var out strings.Builder
	writeTeam(&out, view)
	if !strings.Contains(out.String(), "\n      first line\n      second line\n") {
		t.Fatalf("message newlines were not preserved:\n%s", out.String())
	}
}
