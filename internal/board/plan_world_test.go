package board

import (
	"testing"
	"time"

	usagefacts "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/plan"
)

func TestPlanItemsSeparatesWorkingFromRead(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	started := now.Add(-20 * time.Minute)
	model := Model{Columns: []ColumnView{{Cards: []Card{
		{ID: "build", Title: "build", Stage: StageInProgress, Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "builder"}}},
		{ID: "review", Title: "review", Stage: StageInReview, ReviewVerdicts: []ReviewVerdict{
			{Verdict: "go", Seat: Participant{Session: "s1", Handle: "reviewer"}},
			{Verdict: "go", Historical: true, Seat: Participant{Session: "s1", Handle: "old"}},
		}},
		{ID: "rework", Title: "rework", Stage: StageInReview, ReviewVerdicts: []ReviewVerdict{{Verdict: "no_go", Seat: Participant{Session: "s1", Handle: "reviewer"}}}},
		{ID: "shipped", Stage: StageShipped},
	}}}}
	activity := TaskActivityReport{Active: []ActiveTaskActivity{
		{CardID: "build", Stage: "doing", StartedAt: &started, Owners: []TaskOwner{{Kind: "agent", Session: "s1", Handle: "builder"}}},
		{CardID: "review", Stage: "in_review", Owners: []TaskOwner{{Kind: "agent", Session: "s1", Handle: "reviewer"}}},
	}}
	items, _ := planItems(Snapshot{HostID: "host"}, model, activity, now)
	if len(items) != 3 {
		t.Fatalf("items = %d, want 3: %+v", len(items), items)
	}
	byID := map[string]plan.Item{}
	for _, item := range items {
		byID[item.ID] = item
		if item.Class != plan.SizeUnknown {
			t.Errorf("%s model size inferred as %q", item.ID, item.Class)
		}
	}
	if got := byID["build"].Working; len(got) != 1 || got[0] != "host/s1/builder" {
		t.Errorf("working = %v", got)
	}
	if got := byID["build"].Read; len(got) != 0 {
		t.Errorf("builder read = %v, want none", got)
	}
	if got := byID["review"].Read; len(got) != 1 || got[0] != "host/s1/reviewer" {
		t.Errorf("review read = %v", got)
	}
	if got := byID["review"].Working; len(got) != 1 || got[0] != "host/s1/reviewer" {
		t.Errorf("active reviewer working = %v", got)
	}
	if got := byID["rework"].Stage; got != plan.Rework {
		t.Errorf("negative verdict stage = %q, want rework", got)
	}
}

func TestPlanSeatsKeepsUsageOnlySeatExternal(t *testing.T) {
	s := Snapshot{HostID: "host", Usage: &UsageView{Accounts: []AccountUsage{{
		Key: "account", Workers: []WorkerUsage{{Session: "s2", Handle: "remote"}},
	}}}}
	seats := planSeats(s)
	if len(seats) != 1 {
		t.Fatalf("seats = %+v", seats)
	}
	if !seats[0].External || seats[0].Workers != 1 || seats[0].Account != "account" {
		t.Fatalf("usage-only seat = %+v", seats[0])
	}
}

func TestPlanWindowUsesReportedPercentAndFreshness(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	used := 25.0
	window, ok := planWindow(usagefacts.Limit{Kind: "window", Name: "5h", Status: "fresh", UsedPercent: &used, WindowMinutes: 300, AsOf: now, ResetsAt: &reset}, now)
	if !ok || window.Used == nil || *window.Used != .25 {
		t.Fatalf("window = %+v, %v", window, ok)
	}
	if _, ok := planWindow(usagefacts.Limit{Kind: "window", Status: "stale", UsedPercent: &used, WindowMinutes: 300, AsOf: now, ResetsAt: &reset}, now); ok {
		t.Fatal("stale window became capacity")
	}
}

func TestPlanMachinesOmitsStaleLoad(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	fresh := MachineLoad{At: now.Add(-time.Minute), Load1: 2.5, LoadKnown: true, Cores: 8}
	if got := planMachines("host", fresh, now); len(got) != 1 || got[0].Load == nil || *got[0].Load != 2.5 {
		t.Fatalf("fresh machine = %+v", got)
	}
	fresh.At = now.Add(-machineLoadOldAfter - time.Second)
	if got := planMachines("host", fresh, now); got != nil {
		t.Fatalf("stale machine = %+v", got)
	}
}

func TestPlanHistoryBoundsNewestCompletions(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	activity := TaskActivityReport{History: make([]HistoryTaskActivity, planHistoryLimit+1)}
	for i := range activity.History {
		started := now.Add(-24*time.Hour - time.Duration(i)*time.Second)
		seconds := 60.0
		activity.History[i] = HistoryTaskActivity{
			CardID: "card", Exclusive: true, StartedAt: &started,
			CompletedAt: now.Add(-time.Duration(i) * time.Second), ActiveSeconds: &seconds,
		}
	}
	rows := planHistory(Snapshot{HostID: "host"}, Model{}, activity, nil, nil, now)
	if len(rows) != planHistoryLimit {
		t.Fatalf("history = %d, want %d", len(rows), planHistoryLimit)
	}
	if !rows[0].FinishedAt.Equal(now) || !rows[len(rows)-1].FinishedAt.Equal(now.Add(-(planHistoryLimit-1)*time.Second)) {
		t.Fatalf("history bounds = %s .. %s", rows[0].FinishedAt, rows[len(rows)-1].FinishedAt)
	}
}

func TestPlanCardStageKeepsUnknownBlocker(t *testing.T) {
	stage, blocked, _ := planCardStage(Card{ID: "blocked", Stage: StageBlocked})
	if stage != plan.Ready || !blocked {
		t.Fatalf("stage = %q blocked=%v", stage, blocked)
	}
}
