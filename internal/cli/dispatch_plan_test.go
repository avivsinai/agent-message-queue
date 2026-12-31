package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		{ID: "r7km", Stage: plan.Ready, Priority: plan.P3, Since: ago(6000)},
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
Open now:  build 2 (2 free workers can take one)  review 1 (3 free workers can take one)  rework 1 (3 free workers can take one)

 ben   review  #3171 empty board    first by priority and the time it still needs: waits 38 min, priority 1, about 0.7 h until users have it, this seat sends back 100 % of its reviews, open builds 0
 ada   rework  qx41 quality report  this seat built it and still knows it: waits 6 min, priority 1, about 1.2 h until users have it
 cleo  build   nz4u task size       first by priority and the time it still needs: waits 5.0 h, priority 2, about 1.5 h until users have it
 dana  wait                         its account has too little usage left for one more task: 5 % left, a task uses about 19 %, tasks to pay for 1; until Thu 02:00 UTC

Not known:
 class of r7km: counted as medium size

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
