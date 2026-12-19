package board

import (
	"strings"
	"testing"
	"time"
)

func TestTeamList(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "measured state and non-team seats", run: teamListUsesMeasuredStateAndIncludesNonTeamSeats},
		{name: "existing station facts and server rows", run: teamListUsesExistingStationFactsAndServerRows},
		{name: "non-team panel opens and returns", run: teamListNonTeamPanelOpensAndReturns},
	} {
		t.Run(test.name, test.run)
	}
}

func teamListUsesMeasuredStateAndIncludesNonTeamSeats(t *testing.T) {
	root := t.TempDir()
	writeTeamRecordAt(t, root, "alpha", "", "2026-12-01T09:00:00Z")
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	m := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Roster: []RosterSession{
		{Session: "base", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "base", Handle: "coordinator", Role: "coordinator", ValidHandle: true}}}},
		{Session: "alpha", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "lead", Role: "lead", ValidHandle: true}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder", Role: "coder", ValidHandle: true}},
		}},
		{Session: "", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "", Handle: "base-coder", Role: "coder", Model: "base-model", ValidHandle: true}}}},
	}, Stations: []Station{
		{Session: "base", Handle: "coordinator", State: StationQuiet},
		{Session: "alpha", Handle: "lead", State: StationQuiet},
		{Session: "alpha", Handle: "coder", State: StationStalled},
		{Session: "", Handle: "base-coder", State: StationWorking},
	}}
	m.Asks = []Ask{{Key: "q", Kind: "question", Human: true, From: Participant{Session: "alpha", Handle: "coder"}, Opened: now}}
	m.Inbox.Items = []OwnerItem{{ID: "q", Kind: "question"}}
	snapshot := Snapshot{BaseRoot: root, Messages: map[string]Message{"q": {Key: "q", ID: "q", Session: "alpha", From: "coder", Kind: "question"}}}
	snapshot.fillTeam(&m)
	if m.TeamPage.Org == nil || len(m.TeamPage.Org.Teams) != 1 || m.TeamPage.Org.Teams[0].Coders[0].State != "waits" {
		t.Fatalf("real TeamOrg waiting projection = %+v", m.TeamPage.Org)
	}
	rows, filters := buildTeamListRows(m, m.TeamPage.Org)
	byHandle := map[string]TeamListRow{}
	for _, row := range rows {
		byHandle[row.Handle] = row
	}
	// Owner waits erased the measured stalled state.
	if got := byHandle["coder"].Groups; got != "look you" {
		t.Fatalf("stalled waiting coder groups = %q", got)
	}
	// Non-team stations disappeared from All and state filters instead of getting a real panel.
	base := byHandle["base-coder"]
	if base.Team != "Not on a team" || base.Groups != "working" || !base.StandalonePanel || base.PanelID == "" {
		t.Fatalf("non-team List row = %+v", base)
	}
	if len(rows) != 4 {
		t.Fatalf("List rows = %d, want coordinator, lead, coder, and base seat", len(rows))
	}
	counts := map[string]int{}
	for _, filter := range filters {
		counts[filter.Kind] = filter.Count
	}
	if counts["all"] != 4 || counts["look"] != 1 || counts["you"] != 1 || counts["working"] != 1 {
		t.Fatalf("List filter counts = %v", counts)
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for _, want := range []string{`data-team-panel-id="` + base.PanelID + `"`, `id="` + base.PanelID + `" data-team-list-panel`, "Not on a team"} {
		if !strings.Contains(html, want) {
			t.Errorf("Teams List lacks %q", want)
		}
	}
}

func teamListNonTeamPanelOpensAndReturns(t *testing.T) {
	source := teamOrgJS
	start := strings.Index(source, "  function teamPanelParts")
	end := strings.Index(source, "  function teamPanelRouteArticle")
	if start < 0 || end < start {
		t.Fatal("Team panel functions are missing")
	}
	block := source[start:end]
	harness := `
const vm=require("vm");
function classes(){return {add(){},remove(){}};}
function node(id){return {id,hidden:false,parentElement:null,nextSibling:null,children:[],classList:classes(),setAttribute(){},getAttribute(name){return this.attrs&&this.attrs[name];},hasAttribute(name){return name==="data-team-list-panel"&&this.id==="base-panel";},insertBefore(child){child.parentElement=this;},closest(){return homeView;},contains(){return false;},querySelectorAll(){return [];}};}
const custom=node("base-panel"), alpha=node("team/alpha"), base=node("team/base"), body=node("body"), home=node("home"), panel=node("panel"), workspace=node("workspace");
const homeView=node("view");homeView.querySelectorAll=function(selector){return selector===".team-session"?[alpha,base]:[];};
custom.parentElement=home;
const card=node("card");card.attrs={"data-team-panel-id":"base-panel"};
const view=node("teams");view.querySelector=function(selector){return {"[data-team-workspace]":workspace,"[data-team-detail]":panel,"[data-team-detail-body]":body}[selector];};view.querySelectorAll=function(){return [];};
const context={window:{},document:{getElementById(id){return {"base-panel":custom,"team/base":base,"team/alpha":alpha}[id];}},teamPanel:{node:null,home:null,next:null,card:null,session:"",handle:"",route:"team/alpha",coordinator:false,active:false,closed:false}};
vm.createContext(context);vm.runInContext(SOURCE,context);
context.openTeamPanel(view,"","base-coder",card,false);
if(custom.parentElement!==body||custom.hidden||panel.hidden)throw new Error("non-team panel did not open its server section");
context.closeTeamPanel(view,false);
if(custom.parentElement!==home||!custom.hidden||!panel.hidden||alpha.hidden||!base.hidden)throw new Error("non-team panel did not return and restore articles");
context.openTeamPanel(view,"","base-coder",card,false);
context.openTeamPanel(view,"missing","base-coder",null,false);
if(custom.parentElement!==home||!custom.hidden||!panel.hidden||alpha.hidden||!base.hidden)throw new Error("surface change stranded the non-team panel");
`
	runPageScript(t, harness, block)
}

func teamListUsesExistingStationFactsAndServerRows(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	org := &TeamOrgPage{
		Root: &TeamOrgNode{Session: "base", Handle: "coordinator", State: string(StationQuiet), StateWord: "idle"},
		Teams: []TeamOrgTeam{{
			Session: "alpha", Name: "alpha",
			Leads:  []TeamOrgNode{{Session: "alpha", Handle: "lead", Model: "m1", State: string(StationWorking), StateWord: "running"}},
			Coders: []TeamOrgNode{{Session: "alpha", Handle: "coder", Model: "m2", State: string(StationStalled), StateWord: "stalled", WaitingCount: 1}},
		}},
	}
	m := Model{GeneratedAt: now, Config: DefaultConfig(), TeamPage: TeamViewPage{
		Org:      org,
		Sessions: []TeamSessionPage{{Session: "alpha", ID: "team/alpha", Name: "alpha"}},
	}, Stations: []Station{
		{Session: "base", Handle: "coordinator", State: StationQuiet, Harness: "pi", LastActivity: now.Add(-5 * time.Minute)},
		{Session: "alpha", Handle: "lead", State: StationWorking, Harness: "claude", Now: []string{"Ship the List"}, LastActivity: now.Add(-time.Minute)},
		{Session: "alpha", Handle: "coder", State: StationStalled, Harness: "codex", StateWhy: "mail waits"},
	}}
	rows, filters := buildTeamListRows(m, org)
	if len(rows) != 3 {
		t.Fatalf("List rows = %d, want coordinator, lead, and coder", len(rows))
	}
	lead := rows[1]
	if lead.Doing != "Ship the List" || lead.LastActivity != "1 min ago" || lead.Groups != "working" || lead.Harness != "claude" {
		t.Fatalf("lead List facts = %+v", lead)
	}
	coder := rows[2]
	if coder.Groups != "look you" || coder.LastActivity != "not recorded" {
		t.Fatalf("coder List groups = %+v", coder)
	}
	counts := map[string]int{}
	for _, filter := range filters {
		counts[filter.Kind] = filter.Count
	}
	for kind, want := range map[string]int{"all": 3, "look": 1, "you": 1, "working": 1, "idle": 1} {
		if counts[kind] != want {
			t.Errorf("%s filter = %d, want %d", kind, counts[kind], want)
		}
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	for _, want := range []string{
		`<div class="team-list" data-team-list hidden>`,
		`data-team-list-filter="look"`, `data-team-list-filter="you"`,
		`data-team-list-groups="look you"`, `data-team-list-open`,
		`Ship the List`, `data-label="Last activity"`, `data-team-detail-body`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Teams List lacks %q", want)
		}
	}
}
