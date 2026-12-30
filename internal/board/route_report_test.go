package board

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func routeBead(id, class string, state State, evidence ...Evidence) Item {
	bead := taskActivityBead(id, state, "open", -700, -650)
	bead.Owner = Owner{Kind: OwnerNone}
	bead.Evidence = append(append(bead.Evidence, Evidence{Field: "issue_type", Value: class}), evidence...)
	return bead
}

func newRouteFixture(t *testing.T) *taskActivityFixture {
	t.Helper()
	assigned := routeBead("demo-assigned", "bug", StateQueued)
	assigned.Reason.Text = "bead assigned, not started"
	f := newTaskActivityFixture(t,
		routeBead("demo-next", "bug", StateOpenUnowned), routeBead("demo-other", "feature", StateOpenUnowned),
		routeBead("demo-epic", "epic", StateOpenUnowned), assigned,
		routeBead("t-clean", "bug", StateDone), routeBead("t-withdrawn", "bug", StateDone), routeBead("t-pending", "bug", StateDone),
		routeBead("t-second", "bug", StateDone), routeBead("t-feature", "feature", StateDone))
	initTeamRecordRoot(t, f.state.BaseRoot)
	started := f.now.Add(-20 * time.Hour)
	f.state.Input.Results[0].Result.Roster = []RosterEntry{
		{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, Model: "model-a", StartedAt: started, LastSentAt: f.now},
		{Session: "s1", Handle: "second", ValidHandle: true, Counted: true, Model: "model-b", StartedAt: started, LastSentAt: f.now},
		{Session: "s1", Handle: "lead", Role: "lead", ValidHandle: true, Counted: true, Model: "model-lead", StartedAt: started, LastSentAt: f.now},
	}
	f.task("t-clean", "s1", "worker", "lead", -600, -570, -560)
	f.event("open-withdrawn", "s1", "lead", "todo", -500, map[string]any{"task_ref": "t-withdrawn"}, "worker")
	f.event("finish-withdrawn", "s1", "lead", "decision", -470, map[string]any{"dispatch_finish": "withdrawn"}, "worker")
	key := f.state.BaseRoot + "#finish-withdrawn"
	finish := f.state.Messages[key]
	finish.Refs = []string{"open-withdrawn"}
	f.state.Messages[key] = finish
	f.event("open-pending", "s1", "lead", "status", -100, map[string]any{"event": "assigned", "task": "t-pending"}, "worker")
	f.event("deliver-pending", "s1", "worker", "handoff", -90, modelHistoryDelivery("t-pending", strings.Repeat("a", 40), "S"), "lead")
	f.task("t-second", "s1", "second", "lead", -600, -540, -530)
	f.task("t-feature", "s1", "worker", "lead", -300, -290, -280)
	f.task("t-no-bead", "s1", "second", "lead", -200, -190, -180)

	resets := f.now.Add(time.Hour)
	account := func(key, handle string, used float64) AccountUsage {
		return AccountUsage{Key: key, Workers: []WorkerUsage{{Session: "s1", Handle: handle}}, Limits: []usage.Limit{
			{Kind: "window", Name: "5h", AsOf: f.now, ResetsAt: &resets, UsedPercent: &used}}}
	}
	f.state.Usage = &UsageView{Accounts: []AccountUsage{account("one", "worker", 40), account("two", "second", 98.5)}}
	f.state.PublishedAt = f.now
	return f
}

func (f *taskActivityFixture) route(bead string) (RouteReport, error) {
	return f.state.RouteReport(DefaultConfig(), Freshness{}, f.now, bead, RouteOptions{Since: 24 * time.Hour, ReservePercent: 1})
}

func TestRouteReportRanksLiveModelsFromMaturedTasks(t *testing.T) {
	f := newRouteFixture(t)
	report, err := f.route("demo-next")
	if err != nil {
		t.Fatal(err)
	}
	if report.Class != "bug" || report.OtherReady != 1 || report.Unclassified != 1 || report.Unattributed != 0 || len(report.Candidates) != 2 {
		t.Fatalf("report = %+v", report)
	}
	near := func(name string, got *float64, want float64) {
		t.Helper()
		if got == nil || math.Abs(*got-want) > 1e-9 {
			t.Fatalf("%s = %v, want %g", name, got, want)
		}
	}
	// One clean task and one withdrawn task of 30 minutes each; the task in
	// review is pending. The other model has one clean task of 60 minutes.
	a, b := report.Candidates[0], report.Candidates[1]
	if a.Model != "model-a" || a.Clean != 1 || a.Matured != 2 || a.Pending != 1 || *a.Quanta != 60 || !a.CostUnavailable {
		t.Fatalf("first = %+v", a)
	}
	near("a p_hat", &a.PHat, 5.0/6)
	near("a net", a.NetScore, 60*(5.0/6)/30)
	if b.Model != "model-b" || b.Clean != 1 || b.Matured != 1 || *b.Quanta != 1 {
		t.Fatalf("second = %+v", b)
	}
	// demo-other: model-b has no feature task, so 60*1/10; model-a 60*0.6/10.
	near("b opportunity cost", b.OpportunityCost, 6-3.6)
	near("b net", b.NetScore, 0.6-2.4)
	if report.Recommended == nil || report.Recommended.Model != "model-a" {
		t.Fatalf("recommended = %+v", report.Recommended)
	}
}

// Review finding on this change: a bead withdrawn from one seat and reopened
// on another is a miss for the first seat and still pending for the second.
func TestRouteReportKeepsAReassignedTaskOnBothSeats(t *testing.T) {
	f := newRouteFixture(t)
	f.event("reopen", "s1", "lead", "todo", -460, map[string]any{"task_ref": "t-withdrawn"}, "second")
	f.event("redeliver", "s1", "second", "handoff", -450, modelHistoryDelivery("t-withdrawn", strings.Repeat("b", 40), "S"), "lead")
	report, err := f.route("demo-next")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range report.Candidates {
		n, pending := 2, 1 // model-a, as before the reassignment
		if row.Model == "model-b" {
			n = 1
		}
		if row.Matured != n || row.Pending != pending {
			t.Errorf("%s: n %d, pending %d; want %d, %d", row.Model, row.Matured, row.Pending, n, pending)
		}
	}
}

func TestRouteReportLeavesAnExpiredQuotaReadingUnknown(t *testing.T) {
	f := newRouteFixture(t)
	past := f.now.Add(-time.Minute)
	f.state.Usage.Accounts[0].Limits[0].ResetsAt = &past
	report, err := f.route("demo-next")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range report.Candidates {
		if row.Model == "model-a" && (row.Quanta != nil || row.NetScore != nil) {
			t.Fatalf("expired reading priced: %+v", row)
		}
	}
}

func TestRouteReportRefusesATaskThatIsNotReady(t *testing.T) {
	f := newRouteFixture(t)
	for bead, want := range map[string]struct {
		code int
		text string
	}{
		"demo-epic":     {exitcode.ExitActionRequired, "parent of other beads"},
		"demo-assigned": {exitcode.ExitActionRequired, "bead assigned, not started"},
		"t-clean":       {exitcode.ExitNotFound, "no open bead"},
	} {
		_, err := f.route(bead)
		if err == nil || exitcode.GetExitCode(err) != want.code || !strings.Contains(err.Error(), want.text) {
			t.Errorf("%s: %v", bead, err)
		}
	}
}
