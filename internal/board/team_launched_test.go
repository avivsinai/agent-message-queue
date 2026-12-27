package board

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestLaunchedTicketSessionAppearsOnTeamWithoutRecord(t *testing.T) {
	base := t.TempDir()
	session := filepath.Join(base, "plain")
	if err := fsq.EnsureRootDirs(session); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(session)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(session, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	writeLaunchedTeamTicket(t, root, "plain-lead", &agentidentity.LaunchFacts{Role: "lead", Model: "model-a"})
	writeLaunchedTeamTicket(t, root, "plain-other", nil)
	model := Model{Roster: []RosterSession{{Session: "plain", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "plain", Handle: "plain-lead", Harness: "pi", Role: "lead", Model: "model-a"}},
		{RosterEntry: RosterEntry{Session: "plain", Handle: "plain-other", Harness: "pi"}},
	}}}}
	(Snapshot{BaseRoot: base}).fillTeam(&model)
	org := buildTeamOrg(model)
	if org == nil || len(org.Teams) != 1 {
		t.Fatalf("launched team chart = %+v", org)
	}
	team := org.Teams[0]
	if len(team.Leads) != 1 || team.Leads[0].Handle != "plain-lead" || len(team.Others) != 1 || team.Others[0].Handle != "plain-other" {
		t.Fatalf("launched team seats = %+v", team)
	}
	if team.Others[0].Model != "" || team.LeadNote != "" {
		t.Fatalf("role-less facts were inferred: %+v", team.Others[0])
	}
	var text strings.Builder
	writeTeamOrg(&text, org)
	if !strings.Contains(text.String(), "role not declared") || !strings.Contains(text.String(), "model not recorded") {
		t.Fatalf("role-less labels missing:\n%s", text.String())
	}
	if _, err := os.Stat(filepath.Join(base, "extensions", "amq-team", "teams")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reader created a team record: %v", err)
	}
}

func TestRecordlessRosterWithoutLaunchTicketStaysOffTeam(t *testing.T) {
	lead := RosterAgent{RosterEntry: RosterEntry{Session: "ordinary", Handle: "ordinary-lead", Harness: "pi", Role: "lead"}}
	for _, test := range []struct {
		name       string
		agents     []RosterAgent
		ticket     string
		badMode    bool
		badRoot    bool
		closeState *LaunchCloseState
		emptyPage  bool
	}{
		{name: "missing ticket", agents: []RosterAgent{lead}},
		{name: "unreadable ticket", agents: []RosterAgent{lead}, ticket: "ordinary-lead", badMode: true},
		{name: "unreadable root", agents: []RosterAgent{lead}, badRoot: true},
		{name: "role-less unreadable ticket", agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "ordinary", Handle: "ordinary-other"}}}, ticket: "ordinary-other", badMode: true},
		{name: "human ticket only", agents: []RosterAgent{lead, {RosterEntry: RosterEntry{Session: "ordinary", Handle: "user", Human: true}}}, ticket: "user"},
		{name: "ticket outside roster", agents: []RosterAgent{lead}, ticket: "outside-roster"},
		{name: "closed launch", agents: []RosterAgent{lead}, ticket: "ordinary-lead", closeState: &LaunchCloseState{Outcome: "already_closed"}},
		{name: "coordinator only", agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "ordinary", Handle: "ordinary-coordinator", Role: "coordinator"}}}, ticket: "ordinary-coordinator", emptyPage: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := t.TempDir()
			session := filepath.Join(base, "ordinary")
			if err := fsq.EnsureRootDirs(session); err != nil {
				t.Fatal(err)
			}
			identity, err := fsq.SnapshotDeliveryRoot(session)
			if err != nil {
				t.Fatal(err)
			}
			root, err := fsq.OpenDeliveryRoot(session, identity)
			if err != nil {
				t.Fatal(err)
			}
			if test.ticket != "" {
				writeLaunchedTeamTicket(t, root, test.ticket, nil)
			}
			if err := root.Close(); err != nil {
				t.Fatal(err)
			}
			if test.badMode {
				if err := os.Chmod(launch.ExecutionTicketPath(session, test.ticket), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if test.badRoot {
				if err := os.RemoveAll(session); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(session, []byte("not a queue root"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			model := Model{Roster: []RosterSession{{Session: "ordinary", Agents: test.agents}}}
			if test.closeState != nil {
				model.LaunchSessions = []SessionInfo{{Name: "ordinary", Close: test.closeState}}
			}
			(Snapshot{BaseRoot: base}).fillTeam(&model)
			if org := buildTeamOrg(model); org != nil {
				t.Fatalf("ineligible session became a chart team: %+v", org)
			}
			if test.closeState != nil {
				if len(model.TeamPage.Sessions) != 1 || !model.TeamPage.Sessions[0].Closed {
					t.Fatalf("closed launch was not retained as closed: %+v", model.TeamPage)
				}
				return
			}
			if test.emptyPage {
				if len(model.TeamPage.Sessions) != 0 {
					t.Fatalf("coordinator-only session became an empty Team page: %+v", model.TeamPage)
				}
				return
			}
			if len(model.TeamPage.Sessions) != 1 {
				t.Fatalf("recordless roster left the Team page: %+v", model.TeamPage)
			}
			errors := model.TeamPage.Sessions[0].ThreadErrors
			if test.badMode || test.badRoot {
				if len(errors) != 1 || errors[0] != "launch ticket for ordinary could not be read" {
					t.Fatalf("unreadable launch evidence note = %q", errors)
				}
			} else if len(errors) != 0 {
				t.Fatalf("readable launch evidence produced a note: %q", errors)
			}
			teams, ok := teamViewFields(model)["teams"].([]TeamSessionPage)
			if !ok || len(teams) != 1 {
				t.Fatalf("recordless roster left Team JSON: %+v", teamViewFields(model))
			}
		})
	}
}

func TestRoleLessOnlyLaunchAppearsUnderOthers(t *testing.T) {
	base := t.TempDir()
	model := Model{Roster: []RosterSession{{Session: "plain", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "plain", Handle: "plain-other", Harness: "pi"}},
	}}}}
	writeLaunchedTeamTicketsForModel(t, base, model)
	(Snapshot{BaseRoot: base}).fillTeam(&model)
	org := buildTeamOrg(model)
	if org == nil || len(org.Teams) != 1 || len(org.Teams[0].Others) != 1 || org.Teams[0].Others[0].Handle != "plain-other" {
		t.Fatalf("role-less ticket did not recover its seat: %+v", org)
	}
	if org.Teams[0].LeadNote != "no lead recorded" {
		t.Fatalf("role-less launch lead note = %q", org.Teams[0].LeadNote)
	}
}

func writeLaunchedTeamTicketsForModel(t *testing.T, base string, model Model) {
	t.Helper()
	for _, group := range model.Roster {
		if group.Session == "" {
			continue
		}
		session := filepath.Join(base, group.Session)
		if err := fsq.EnsureRootDirs(session); err != nil {
			t.Fatal(err)
		}
		identity, err := fsq.SnapshotDeliveryRoot(session)
		if err != nil {
			t.Fatal(err)
		}
		root, err := fsq.OpenDeliveryRoot(session, identity)
		if err != nil {
			t.Fatal(err)
		}
		for _, agent := range append(append([]RosterAgent(nil), group.Agents...), group.Quiet...) {
			if agent.Human {
				continue
			}
			var facts *agentidentity.LaunchFacts
			if agent.Role != "" || agent.Model != "" || agent.Cwd != "" {
				facts = &agentidentity.LaunchFacts{Role: agent.Role, Model: agent.Model, Cwd: agent.Cwd}
			}
			writeLaunchedTeamTicket(t, root, agent.Handle, facts)
		}
		if err := root.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func writeLaunchedTeamTicket(t *testing.T, root *fsq.DeliveryRoot, handle string, facts *agentidentity.LaunchFacts) {
	t.Helper()
	nonce := "11111111-1111-4111-8111-111111111111"
	canonicalRoot, err := filepath.EvalSymlinks(root.Base())
	if err != nil {
		t.Fatal(err)
	}
	ticket := launch.ExecutionTicket{Version: launch.ExecutionTicketVersion, Handle: handle, LaunchNonce: nonce,
		Mode: launch.AdapterModeMint, Provider: "pi", State: launch.ExecutionAcknowledged, Reason: "child_spawn_acknowledged",
		ProjectRoot: t.TempDir(), ProjectIdentity: "project", SessionRoot: canonicalRoot, SessionIdentity: "session",
		Cwd: root.Base(), CwdIdentity: "cwd", ProviderExecutable: "/provider", ProviderExecutableIdentity: "provider",
		AMQExecutable: "/amq", AMQExecutableIdentity: "amq", EnvDigest: "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
		TargetArgv: []string{"provider"}, Launch: facts}
	lease, err := launch.AcquireLease(root, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

// A launched team without a record names the project folder on the page,
// not the folder of its mail. The CLI text and the JSON keep the released
// value.
func TestLaunchedTeamWithoutRecordNamesTheProjectFolderOnThePage(t *testing.T) {
	project := filepath.Join(t.TempDir(), "proj")
	base := filepath.Join(project, ".agent-mail")
	session := filepath.Join(base, "plain")
	if err := fsq.EnsureRootDirs(session); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(session)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(session, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	writeLaunchedTeamTicket(t, root, "plain-lead", &agentidentity.LaunchFacts{Role: "lead", Model: "model-a"})
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	model := Model{Dir: project, BaseRoot: base, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), labelKey: testLabelKey,
		Roster: []RosterSession{{Session: "plain", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "plain", Handle: "plain-lead", Harness: "pi", Role: "lead", Model: "model-a"}},
		}}}}
	(Snapshot{BaseRoot: base}).fillTeam(&model)
	var page strings.Builder
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	facts := regexp.MustCompile(`<p class="team-facts">([^<]*)</p>`).FindStringSubmatch(page.String())
	if len(facts) != 2 || !strings.HasPrefix(facts[1], "Repo proj · ") || strings.Contains(page.String(), "Repo .agent-mail") {
		t.Fatalf("team facts line = %q, want the project folder", facts)
	}
	var text strings.Builder
	writeTeam(&text, model.TeamPage)
	if len(model.TeamPage.Sessions) != 1 || model.TeamPage.Sessions[0].Repo != ".agent-mail" || !strings.Contains(text.String(), "  Repo .agent-mail · ") {
		t.Fatalf("CLI text or JSON lost the released repo value:\n%s", text.String())
	}
}
