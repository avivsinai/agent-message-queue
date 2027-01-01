package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
)

func TestDispatchPlanPrintsTheStoredPlan(t *testing.T) {
	root := t.TempDir()
	project, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
	id := func(handle string) string { return plan.SeatID("h", "s", handle) }
	used, load, cores := 0.95, 3.0, 8
	world := plan.World{Project: project, Host: "h", Now: now, Generation: 91822,
		Machines: []plan.Machine{{Host: "h", Load: &load, Cores: &cores, ReadAt: now}},
		Accounts: []plan.Account{{ID: "login", Windows: []plan.Window{{Name: "7d", Period: 7 * 24 * time.Hour,
			Used: &used, ReadAt: now, Reset: now.Add(14 * time.Hour)}}}},
	}
	for _, handle := range []string{"ada", "ben", "cleo", "dana"} {
		world.Seats = append(world.Seats, plan.Seat{Host: "h", Session: "s", Handle: handle, Workers: 1})
		passed := handle != "ben"
		world.History = append(world.History, plan.HistoryRow{Kind: plan.Inspect, Size: plan.Medium, Hours: .1, Reviewer: id(handle), Pass: &passed})
	}
	world.Seats[3].Account = "login"
	for range 5 {
		world.History = append(world.History, plan.HistoryRow{Account: "login", Kind: plan.Build, Size: plan.Medium, Hours: 1, StartedAt: ago(60)})
	}
	world.Items = []plan.Item{
		{ID: "#3171", Title: "empty board", Stage: plan.Review, Class: plan.Small, Priority: plan.P1, Since: ago(38), Holder: id("ada"), Authors: []string{id("ada")}},
		{ID: "qx41", Title: "quality report", Stage: plan.Rework, Class: plan.Medium, Priority: plan.P1, Since: ago(6), Holder: id("ada"), Authors: []string{id("ada")}},
		{ID: "nz4u", Title: "task size", Stage: plan.Ready, Class: plan.Small, Priority: plan.P2, Since: ago(300)},
		{ID: "r7km", Stage: plan.Ready, Priority: plan.P3, Since: ago(6000), ReadySince: ago(6000)},
	}
	if err := planstore.Write(root, world, plan.Compute(world)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		now  time.Time
		want string
	}{
		{now: now.Add(40 * time.Second), want: `Now limited by: build. 2 open, 2 free workers can take one; about 3.4 h of work left.
Open now:  build 2 (up to 2 per worker; 2 free workers can take one)  review 1 (3 free workers can take one)  rework 1 (3 free workers can take one)

In order of priority and the time that is left.
 ben   review  #3171 empty board    waits 38 min, priority 1, about 0.7 h until users have it
 ada   rework  qx41 quality report  this seat built it and still knows it: waits 6 min, priority 1, about 1.2 h until users have it
 cleo  build   nz4u task size       waits 5.0 h, priority 2, about 1.5 h until users have it
 dana  wait                         its account has too little usage left for one more task: 5 % left, a task uses about 19 %, tasks to pay for 1; until Thu 02:00 UTC
Ready for over 72 hours without a start: r7km (4 days). Raise the priority, split the work or close it.

Not known:
 Build times are starting values: 0 of 5 measured builds.
 class of r7km: counted as medium size
 Release times are starting values: 0 of 5 measured releases.
 Repair times are starting values: 0 of 5 measured repairs (S, M).
 Review pass rates are starting values: 0 of 5 measured reviews (S, M).
 Review times are starting values: 0 of 5 measured reviews (S); 4 of 5 measured reviews (M).
 usage of ada, ben, cleo: this seat has no account; no usage limit was counted

From: snapshot 91822, 40 s old. Advice only.
`},
		{args: []string{"--why", "nz4u"}, now: now.Add(3 * time.Hour), want: `This plan is 3.0 h old. Check that amq-board sync --watch runs.

nz4u task size: build by cleo. first by priority and the time it still needs: waits 5.0 h, priority 2, about 1.5 h until users have it
 not ada   it has as many open builds as the plan allows: open builds 2, limit 2; waits for one of them to merge
 not ben   all its workers are busy
 not dana  its account has too little usage left for one more task: 5 % left, a task uses about 19 %, tasks to pay for 1; until Thu 02:00 UTC

From: snapshot 91822, 3.0 h old. Advice only.
`},
	} {
		got, err := captureStdout(t, func() error { return dispatchPlan(append([]string{"--root", root}, tc.args...), tc.now) })
		if err != nil || got != tc.want {
			t.Errorf("amq dispatch plan %q: %v\n--- got\n%s--- want\n%s", tc.args, err, got, tc.want)
		}
	}
	if err := dispatchPlan([]string{"--root", root, "--why", "none"}, now); GetExitCode(err) != ExitNotFound {
		t.Errorf("unknown item: %v", err)
	}
	if err := dispatchPlan([]string{"--root", t.TempDir()}, now); GetExitCode(err) != ExitActionRequired {
		t.Errorf("no plan: %v", err)
	}
}

func publishedPlanText(t *testing.T, now time.Time, items []board.Item, roster []board.RosterEntry, messages map[string]board.Message) string {
	t.Helper()
	tasks := map[string]board.Task{}
	facts := map[string]board.AliasFact{}
	var forge []board.Item
	for _, item := range items {
		if item.Ref.Kind != board.RefBead {
			forge = append(forge, item)
			continue
		}
		item.Namespace = "/work/.beads"
		alias := "beads:/work/.beads:" + item.Ref.ID
		tasks["task-"+item.Ref.ID] = board.Task{ID: "task-" + item.Ref.ID, Title: item.Title, Authority: alias, Aliases: []string{alias}}
		facts[alias] = board.AliasFact{Alias: alias, Fact: item, ObservedAt: now}
	}
	state := board.Snapshot{
		BaseRoot: t.TempDir(), HostID: "h", Generation: 1, PublishedAt: now,
		Tasks: tasks, Facts: facts, Usage: &board.UsageView{}, Messages: messages,
		Input: board.Input{Now: now, Config: board.DefaultConfig(), Results: []board.NamedResult{
			{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now, Roster: roster, AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "s1"}}}}},
			{Name: "source", Result: board.Result{Status: board.StatusOK, ObservedAt: now, Items: forge}},
		}},
	}
	world, err := state.PlanWorld(board.DefaultConfig(), board.Freshness{Generation: 1, At: now})
	if err != nil {
		t.Fatal(err)
	}
	return planText(world, plan.Compute(world))
}

func TestPublishedSnapshotPlanTextUsesOnlyKnownFacts(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	live := func(handle string) board.RosterEntry {
		return board.RosterEntry{Session: "s1", Handle: handle, ValidHandle: true, Counted: true, PresenceSource: "notifier_live"}
	}
	bead := func(issueType string) board.Item {
		return board.Item{
			Source: "beads", Ref: board.Ref{Kind: board.RefBead, ID: "demo-" + issueType}, Title: "demo " + issueType,
			State: board.StateQueued, Structural: true, Owner: board.Owner{Kind: board.OwnerAgent, Session: "s1", Handle: "builder"},
			Reason:   board.Reason{Field: "status", Since: now.Add(-time.Hour)},
			Evidence: []board.Evidence{{Field: "priority", Value: "2"}, {Field: "issue_type", Value: issueType}, {Field: "createdAt", At: now.Add(-2 * time.Hour)}},
		}
	}
	ref, ok := board.GitHubRepoRef("acme/app", 7)
	if !ok {
		t.Fatal("cannot make test pull request ref")
	}
	pull := board.Item{
		Source: "github", Ref: ref, Title: "review the collector", State: board.StateActive, Structural: true,
		Owner:    board.Owner{Kind: board.OwnerAgent, Session: "s1", Handle: "builder"},
		Reason:   board.Reason{Field: "state", Since: now.Add(-2 * time.Hour)},
		Evidence: []board.Evidence{{Field: "type", Value: board.ForgePullRequest}, {Field: "createdAt", At: now.Add(-2 * time.Hour)}},
	}
	approved := pull
	approved.Evidence = append(append([]board.Evidence(nil), pull.Evidence...), board.Evidence{Field: "reviewDecision", Value: "APPROVED", At: now.Add(-30 * time.Minute)})
	rework := pull
	rework.Owner = board.Owner{Kind: board.OwnerContributor, Handle: "octocat"}
	rework.Evidence = append(append([]board.Evidence(nil), pull.Evidence...), board.Evidence{Field: "reviewDecision", Value: "CHANGES_REQUESTED", At: now.Add(-30 * time.Minute)})
	assigned := bead("task")
	assigned.Owner = board.Owner{Kind: board.OwnerAgent, Session: "s1", Handle: "other"}
	request := func() map[string]board.Message {
		return map[string]board.Message{"s1#request": {
			Key: "s1#request", Namespace: "s1", ID: "request", Kind: format.KindReviewRequest,
			From: "builder", To: []string{"reviewer"}, Thread: "p2p/builder__reviewer", Subject: "Review #7",
			Created: now.Add(-30 * time.Minute).Format(time.RFC3339),
			Copies:  []board.MessageCopy{{Session: "s1", Agents: []string{"builder", "reviewer"}}},
			Context: map[string]any{boardcontract.HandoffKey: map[string]any{
				"commit": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "reviewer": "reviewer", "pull_request": "https://github.com/acme/app/pull/7",
			}},
		}}
	}
	for _, tc := range []struct {
		name     string
		items    []board.Item
		roster   []board.RosterEntry
		messages map[string]board.Message
		want     []string
		notWant  []string
	}{
		{name: "ready only and unknown stage time", items: []board.Item{bead("task")}, roster: []board.RosterEntry{live("builder")},
			want: []string{"demo task"}, notWant: []string{"review 1", "rework 1", "open questions", "waits 1.0 h"}},
		{name: "ready bead uses its assignee", items: []board.Item{assigned}, roster: []board.RosterEntry{live("builder"), live("other")},
			want: []string{"other", "build  demo-task"}, notWant: []string{"builder  build  demo-task"}},
		{name: "epic without a child", items: []board.Item{bead("epic")}, roster: []board.RosterEntry{live("builder")},
			want: []string{"no open work"}, notWant: []string{"demo epic"}},
		{name: "owner only", items: []board.Item{bead("decision")}, roster: []board.RosterEntry{live("builder")},
			want: []string{"owner 1"}, notWant: []string{"open questions"}},
		{name: "unrequested review displays open time", items: []board.Item{pull}, roster: []board.RosterEntry{live("builder"), live("reviewer")},
			want: []string{"opened 2.0 h ago"}, notWant: []string{"waits 2.0 h"}},
		{name: "review request supplies stage time", items: []board.Item{pull}, roster: []board.RosterEntry{live("builder"), live("reviewer")}, messages: request(),
			want: []string{"#7", "waits 30 min"}, notWant: []string{"opened 2.0 h ago", "every requested reviewer is offline"}},
		{name: "approved review waits for merge", items: []board.Item{approved}, roster: []board.RosterEntry{live("builder"), live("reviewer")},
			want: []string{"merge 1"}, notWant: []string{"reads #7", "review 1"}},
		{name: "outside author owns repair", items: []board.Item{rework}, roster: []board.RosterEntry{live("builder"), live("reviewer")},
			want: []string{"asks octocat to repair it"}, notWant: []string{"build  #7", "reads #7"}},
		{name: "all requested reviewers offline", items: []board.Item{pull}, roster: []board.RosterEntry{live("builder"), {Session: "s1", Handle: "reviewer", ValidHandle: true}, live("other")}, messages: request(),
			want: []string{"every requested reviewer is offline"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := publishedPlanText(t, now, tc.items, tc.roster, tc.messages)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("plan text does not contain %q:\n%s", want, got)
				}
			}
			for _, unwanted := range tc.notWant {
				if strings.Contains(got, unwanted) {
					t.Errorf("plan text contains %q:\n%s", unwanted, got)
				}
			}
		})
	}
}

func TestPlanTextDisclosesUnknownReviewAuthors(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	world := plan.World{Host: "h", Now: now,
		Seats: []plan.Seat{{Host: "h", Session: "s", Handle: "reviewer", Workers: 1}},
		Items: []plan.Item{
			{ID: "#3278", Stage: plan.Review, Class: plan.Small, Priority: plan.P2, Since: now.Add(-time.Hour), Reviews: 1, AuthorUnknown: true},
			{ID: "#3280", Stage: plan.Review, Class: plan.Small, Priority: plan.P2, Since: now.Add(-time.Hour), Reviews: 1, AuthorUnknown: true},
		}}
	computed := plan.Compute(world)
	text := planText(world, computed)
	if !strings.Contains(text, "who built #3278, #3280: check that the reviewer did not build it") {
		t.Fatalf("unknown authors are not named:\n%s", text)
	}
	recommended := false
	for _, move := range computed.Moves {
		recommended = recommended || move.Verb == plan.Inspect && (move.Item == "#3278" || move.Item == "#3280")
	}
	if !recommended {
		t.Fatal("the disclosure suppressed the review recommendation")
	}
}

// Regression for independent review: the plan's stale advice uses the board's
// user and project freshness configuration, with project precedence.
func TestDispatchPlanUsesBoardFreshnessWindow(t *testing.T) {
	for _, tc := range []struct {
		name, userWindow, projectWindow string
	}{
		{name: "user", userWindow: "1ns"},
		{name: "project overrides user", userWindow: "1h", projectWindow: "1ns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
				t.Fatal(err)
			}
			user := []byte(`{"liveness_window":"` + tc.userWindow + `"}`)
			if err := os.WriteFile(filepath.Join(home, ".amq", "board.json"), user, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			projectDir := t.TempDir()
			root := filepath.Join(projectDir, ".agent-mail")
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.projectWindow != "" {
				if err := os.Mkdir(filepath.Join(projectDir, ".amq"), 0o700); err != nil {
					t.Fatal(err)
				}
				project := []byte(`{"liveness_window":"` + tc.projectWindow + `"}`)
				if err := os.WriteFile(filepath.Join(projectDir, ".amq", "board.json"), project, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			project, err := fsq.StableTreeIdentity(root)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
			world := plan.World{Project: project, Generation: 1, Now: now}
			if err := planstore.Write(root, world, plan.Compute(world)); err != nil {
				t.Fatal(err)
			}
			got, err := captureStdout(t, func() error {
				return dispatchPlan([]string{"--root", root}, now.Add(time.Second))
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(got, "This plan is 1 s old. Check that amq-board sync --watch runs.") {
				t.Fatalf("configured stale advice missing:\n%s", got)
			}
		})
	}
}

// Regression for review: a stored stage name cannot write terminal controls.
func TestPlanTextSanitizesStageName(t *testing.T) {
	got := planText(plan.World{}, plan.Plan{Stages: []plan.StagePlan{{Stage: plan.Stage("build\r\x1b[2J"), Open: 1}}})
	if strings.ContainsAny(got, "\r\x1b") {
		t.Fatalf("stage name contains terminal controls: %q", got)
	}
}

func TestDispatchPlanHonorsDispatchPlanSetting(t *testing.T) {
	projectDir := t.TempDir()
	root := filepath.Join(projectDir, ".agent-mail")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	project, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	world := plan.World{Project: project, Generation: 1, Now: now}
	if err := planstore.Write(root, world, plan.Compute(world)); err != nil {
		t.Fatal(err)
	}

	rcPath := filepath.Join(projectDir, ".amqrc")
	if err := os.WriteFile(rcPath, []byte(`{"root":".agent-mail","dispatch":{"plan":"off"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	gotText, err := captureStdout(t, func() error {
		return dispatchPlan([]string{"--root", root}, now.Add(time.Second))
	})
	if err != nil {
		t.Fatalf("dispatchPlan off text err = %v", err)
	}
	if !strings.Contains(gotText, "The flow planner is off") || !strings.Contains(gotText, rcPath) || strings.Contains(gotText, "Advice only") {
		t.Fatalf("dispatchPlan off text = %q, want off notice naming %q without old advice", gotText, rcPath)
	}
	gotJSON, err := captureStdout(t, func() error {
		return dispatchPlan([]string{"--root", root, "--json"}, now.Add(time.Second))
	})
	if err != nil {
		t.Fatalf("dispatchPlan off json err = %v", err)
	}
	if (!strings.Contains(gotJSON, `"mode": "off"`) && !strings.Contains(gotJSON, `"mode":"off"`)) || strings.Contains(gotJSON, `"moves"`) {
		t.Fatalf("dispatchPlan off json = %q, want mode=off and no plan", gotJSON)
	}

	if err := os.WriteFile(rcPath, []byte(`{"root":".agent-mail","dispatch":{"plan":"follow"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	followText, err := captureStdout(t, func() error {
		return dispatchPlan([]string{"--root", root}, now.Add(time.Second))
	})
	if err != nil || !strings.Contains(followText, "Advice only") {
		t.Fatalf("dispatchPlan(follow) = %q, %v; want the read-only stored plan", followText, err)
	}

	content := `{"root":".agent-mail","dispatch":{"plan":"auto"}}`
	if err := os.WriteFile(rcPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	err = dispatchPlan([]string{"--root", root}, now.Add(time.Second))
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), `accepted values are "off", "advise", and "follow"`) {
		t.Fatalf("dispatchPlan(%s) err = %v (code %d), want exit 2 naming accepted values", content, err, GetExitCode(err))
	}
}
