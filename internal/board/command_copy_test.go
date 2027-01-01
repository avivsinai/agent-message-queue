package board

import (
	"strings"
	"testing"
	"time"
)

func renderCommandCopyPage(t *testing.T, model Model, regenerate string, live bool) string {
	t.Helper()
	var out strings.Builder
	var err error
	if live {
		err = writeLiveHTML(&out, model, "owner-token", "")
	} else {
		err = WriteHTML(&out, model, regenerate)
	}
	if err != nil {
		t.Fatal(err)
	}
	return withoutEmbeddedAssets(out.String())
}

func TestViewsReplaceCommandCopyWithRecoverySentences(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	root := "/authenticated/base"
	deviated := OwnerInstruction{ID: "deviated-1", Root: root, Type: "instruction", State: "deviated", Created: now.Add(-time.Hour).Format(time.RFC3339), CurrentID: "resolve-1", Words: "Use the verified subset.", Reason: "Verified subset"}
	open := OwnerInstruction{ID: "open-1", Root: root, Type: "instruction", State: "open", Created: now.Add(-time.Hour).Format(time.RFC3339), PromotionID: "promote-1", CurrentID: "promote-1", PromotedAt: now.Add(-time.Hour).Format(time.RFC3339), Assignee: "lead", Words: "Finish the release check."}
	rules := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), InstructionsRead: true, Instructions: []OwnerInstruction{deviated, open},
		ToolPermissions: &ToolPermissions{Items: []ToolPermission{{ID: "p1", Pattern: "git push", Project: "alpha", Risk: "high", Answer: ToolPermissionRuleWritten, LastSeen: now,
			Forget: &Action{Label: "Forget permission", Command: "amq permissions forget p1"}}}, Counts: map[ToolPermissionAnswer]int{ToolPermissionAll: 1, ToolPermissionRuleWritten: 1}},
	}
	rulesReadOnly := renderCommandCopyPage(t, rules, "", false)
	rulesLive := renderCommandCopyPage(t, rules, "", true)

	team := teamEveryStateModel(t)
	team.Roster[0].Session = ""
	team.Roster[0].Agents[0].Session = ""
	team.Stations[0].Session = ""
	team.TeamPage.Sessions[0].OwnerSendSession = "alpha"
	team.TeamPage.Sessions[0].OwnerSendHandle = "alpha-lead"
	teamReadOnly := renderCommandCopyPage(t, team, "", false)
	teamLive := renderCommandCopyPage(t, team, "", true)
	noTeams := renderCommandCopyPage(t, Model{GeneratedAt: now, PublishedAt: now, Config: DefaultConfig()}, "", false)
	closedTeams := renderCommandCopyPage(t, Model{GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), TeamPage: TeamViewPage{Sessions: []TeamSessionPage{{Session: "closed", ID: "team/closed", Name: "Closed", Closed: true}}}}, "", false)
	offChart := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), Stations: []Station{{Handle: "worker"}}}
	offChartReadOnly := renderCommandCopyPage(t, offChart, "", false)
	offChartLive := renderCommandCopyPage(t, offChart, "", true)

	dead := Station{Session: "s1", Handle: "worker", State: StationOff, Counted: true, Now: []string{"one"}, StartedAt: now.Add(-4 * time.Hour), EvidenceAt: now.Add(-3 * time.Hour), StateWhy: "no wake; last activity 3 h ago"}
	status := Model{BaseRoot: root, GeneratedAt: now, PublishedAt: now, Config: DefaultConfig(), labelKey: testLabelKey,
		Sources:  []SourceView{{Name: "claude-tasks", Status: StatusOK, Partial: true, ObservedAt: now, unboundClaudeLists: []ClaudeUnboundList{{Home: "/h/.claude", List: "team-a"}}, Coverage: Coverage{Detail: UnboundClaudeListGap(testLabelKey, "/h/.claude", "team-a")}}},
		Roster:   []RosterSession{{Session: "alpha", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder", ValidHandle: true, Counted: true, DLQCount: 2}}}}},
		Stations: []Station{dead}, Columns: []ColumnView{{ID: "doing", Cards: []Card{{ID: "one", Title: "First card", Stage: StageInProgress}}}},
		RemovableWorktrees: []RemovableWorktree{{Label: "merged", Seat: "builder", RemoveCommand: "git worktree remove -- ./merged"}, {Label: "private"}},
	}
	statusHTML := renderCommandCopyPage(t, status, "amq-board sync --init", false)
	staleHTML := renderCommandCopyPage(t, Model{Stale: true}, "", false)

	const ownerOnly = "Only you can do this, in a terminal. Ask the coordinator for the exact command."
	const dispatchCopy = `<div class="check-thread" hidden><input type="hidden"> <button type="button" class="btn copy">Copy command</button></div>`
	const sendCopy = `<div class="check-thread" hidden><input type="hidden"> <button type="button" class="btn small copy">Copy command</button></div>`
	tests := []struct {
		name, html, want, old string
	}{
		{name: "01 accept deviation", html: rulesReadOnly, want: ownerOnly, old: "To accept it, run the command in the project folder."},
		{name: "02 accept recovery", html: rulesLive, want: "The acceptance result is unconfirmed, so ask the coordinator to check it before you use Accept this deviation again.", old: dispatchCopy},
		{name: "03 done recovery", html: rulesLive, want: "The completion result is unconfirmed, so ask the coordinator to check it before you use Done again.", old: dispatchCopy},
		{name: "04 drop recovery", html: rulesLive, want: "The drop result is unconfirmed, so ask the coordinator to check it before you use Drop again.", old: dispatchCopy},
		{name: "05 ask again recovery", html: rulesLive, want: "The repeat request is unconfirmed, so ask the coordinator to check it before you use Ask again.", old: dispatchCopy},
		{name: "06 forget permission", html: rulesReadOnly, want: ownerOnly, old: "To forget this answer, run the command in the project folder."},
		{name: "07 no teams", html: noTeams, want: "No teams yet. Ask the coordinator to start one, then approve it in the Inbox.", old: "To start a team yourself, run the command in the repository."},
		{name: "07 closed teams", html: closedTeams, want: "No teams are open. Ask the coordinator to start one, or use Resume team below.", old: "To start a team yourself, run the command in the repository."},
		{name: "08 coordinator read only", html: teamReadOnly, want: "This copy of the board is read-only. Open the live board to message hub.", old: `aria-label="Copy command: message hub"`},
		{name: "09 team send recovery", html: teamLive, want: "The message result is unconfirmed, so ask the team lead to check the thread before you use Send again.", old: sendCopy},
		{name: "10 agent send recovery", html: offChartLive, want: "The message result is unconfirmed, so ask worker to check the thread before you use Send again.", old: sendCopy},
		{name: "11 agent read only", html: offChartReadOnly, want: "This copy of the board is read-only. Open the live board to message worker.", old: `aria-label="Copy command: message worker"`},
		{name: "12 link task list", html: statusHTML, want: ownerOnly, old: "To link the task list to this project, run the command in the project folder."},
		{name: "13 set aside mail", html: statusHTML, want: "could not be read, so AMQ set them aside. Ask the coordinator to inspect them.", old: `aria-label="Copy command: list set-aside messages"`},
		{name: "14 remove worktree", html: statusHTML, want: "This worktree is merged and clean, so ask builder to remove it.", old: `aria-label="Copy remove command for merged"`},
		{name: "15 identify worktree", html: statusHTML, want: "The board cannot identify this worktree safely, so ask the coordinator to identify it and its owner for removal.", old: ">Copy list command</button>"},
		{name: "16 regenerate snapshot", html: statusHTML, want: "This snapshot does not refresh itself, so ask the coordinator to refresh it.", old: `data-command="amq-board sync --init"`},
		{name: "17 health problem", html: statusHTML, want: "Ask the coordinator to fix this problem.", old: `data-command="amq --session s1 wake check --me worker --json"`},
		{name: "18 stale board", html: staleHTML, want: "This board is out of date", old: `data-command="amq-board sync"`},
		{name: "18 stale board actor", html: staleHTML, want: "Ask the coordinator to restart the board.", old: `data-command="amq-board sync"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if !strings.Contains(test.html, test.want) {
				t.Errorf("missing replacement sentence %q", test.want)
			}
			if strings.Contains(test.html, test.old) {
				t.Errorf("old copy control remains %q", test.old)
			}
		})
	}

	for name, html := range map[string]string{"rules read-only": rulesReadOnly, "rules live": rulesLive, "teams read-only": teamReadOnly, "teams live": teamLive, "health": statusHTML, "stale": staleHTML} {
		if strings.Contains(html, "Copy command") || strings.Contains(html, "Copy list command") || strings.Contains(html, "data-copy=") {
			t.Errorf("%s retains a removed copy marker", name)
		}
	}
	if !strings.Contains(offChartLive, "<form data-owner-send-form") || !strings.Contains(offChartLive, `type="submit" class="btn small primary">Send</button>`) {
		t.Error("the live board lost its message form")
	}
}
