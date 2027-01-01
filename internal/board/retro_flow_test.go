package board

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func flowTime(minutes int) time.Time {
	return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(minutes) * time.Minute)
}
func flowAt(minutes int) *time.Time {
	at := flowTime(minutes)
	return &at
}
func flowReview(round int, requested, responded int, verdict string) retroDeliveryReviewHistory {
	return retroDeliveryReviewHistory{round: round, requestedAt: flowTime(requested), reviewedAt: flowTime(responded), verdict: verdict, reviewer: "reviewer", session: "s"}
}
func flowRow(id string, ready, started, merged, released int, reviews []retroDeliveryReviewHistory) RetroDeliveryRow {
	return RetroDeliveryRow{Task: id, DeliveryEventID: "d-" + id, Session: "s", Seat: "builder", Model: "author-model",
		ReadyAt: flowAt(ready), StartedAt: flowAt(started), MergedAt: flowAt(merged), ReleasedAt: flowAt(released), historyReviews: reviews}
}

func TestRetroFlowWorkedExample(t *testing.T) {
	rows := []RetroDeliveryRow{
		flowRow("a", 0, 10, 70, 80, []retroDeliveryReviewHistory{flowReview(1, 20, 30, "fix"), flowReview(2, 50, 60, "pass")}),
		flowRow("b", 0, 35, 65, 75, []retroDeliveryReviewHistory{flowReview(1, 45, 55, "pass")}),
		flowRow("c", 0, 5, 35, 45, []retroDeliveryReviewHistory{flowReview(1, 15, 25, "pass")}),
	}
	rows[2].Seat = "second-seat"
	got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: rows})
	assertMean := func(name string, mean RetroFlowMean, seconds float64, covered int) {
		t.Helper()
		if mean.MeanSeconds == nil || *mean.MeanSeconds != seconds || mean.Covered != covered {
			t.Fatalf("%s = %+v, want %v seconds over %d", name, mean, seconds, covered)
		}
	}
	assertMean("actual", got.Actual, 4000, 3)
	wantStages := []float64{1000, 600, 800, 400, 600, 600}
	for i, stage := range got.Stages {
		if stage.Stage != retroFlowStageNames[i] || stage.Wait != (i == 0 || i == 4 || i == 5) {
			t.Fatalf("stage %d = %+v", i, stage)
		}
		assertMean(stage.Stage, stage.RetroFlowMean, wantStages[i], 3)
	}
	if got.WaitShare == nil || *got.WaitShare != 0.55 || got.WaitRows != 3 {
		t.Fatalf("wait share = %v over %d, want 0.55 over 3", got.WaitShare, got.WaitRows)
	}
	if got.Idle.Seconds == nil || *got.Idle.Seconds != 35*60 || got.Idle.OfSeconds == nil || *got.Idle.OfSeconds != 50*60 || got.Idle.Covered != 3 {
		t.Fatalf("idle = %+v, want 35m of 50m over 3", got.Idle)
	}
	if got.RepairBusy.Seconds == nil || *got.RepairBusy.Seconds != 10*60 || got.RepairBusy.OfSeconds == nil || *got.RepairBusy.OfSeconds != 20*60 || got.RepairBusy.Covered != 3 {
		t.Fatalf("repair busy = %+v, want 10m of 20m over 3", got.RepairBusy)
	}
}

func TestRetroFlowMissingData(t *testing.T) {
	full := func() RetroDeliveryRow {
		return flowRow("a", 0, 10, 70, 80, []retroDeliveryReviewHistory{flowReview(1, 20, 30, "fix"), flowReview(2, 50, 60, "pass")})
	}
	onlyRelease := RetroDeliveryRow{Task: "release", Session: "s", Seat: "builder", MergedAt: flowAt(10), ReleasedAt: flowAt(20)}
	partial := full()
	partial.StartedAt = nil
	noReview := flowRow("no-review", 0, 10, 70, 80, nil)
	missingSeat := full()
	missingSeat.Seat = ""
	baseA, baseB := full(), flowRow("b", 0, 35, 65, 75, []retroDeliveryReviewHistory{flowReview(1, 45, 55, "pass")})
	baseA.Session, baseB.Session = "", ""
	unknownInterval := flowRow("other", 5, 15, 70, 80, []retroDeliveryReviewHistory{flowReview(1, 20, 30, "pass")})
	unknownInterval.StartedAt = nil
	zeroLength := flowRow("zero", 0, 0, 70, 80, []retroDeliveryReviewHistory{flowReview(1, 20, 30, "pass")})
	tests := []struct {
		name     string
		rows     []RetroDeliveryRow
		covered  bool
		coverage [6]int
		check    func(*testing.T, RetroFlowReport)
	}{
		{name: "only merge and release", rows: []RetroDeliveryRow{onlyRelease}, covered: true, coverage: [6]int{0, 0, 0, 0, 0, 1}, check: func(t *testing.T, got RetroFlowReport) {
			if got.Actual.MeanSeconds != nil || got.Stages[5].MeanSeconds == nil || *got.Stages[5].MeanSeconds != 600 || got.WaitShare != nil {
				t.Fatalf("only release evidence = %+v", got)
			}
		}},
		{name: "partial row", rows: []RetroDeliveryRow{partial}, covered: true, coverage: [6]int{0, 0, 1, 1, 1, 1}, check: func(t *testing.T, got RetroFlowReport) {
			if got.Actual.Covered != 1 || got.Stages[3].MeanSeconds == nil || *got.Stages[3].MeanSeconds != 20*60 {
				t.Fatalf("partial evidence = %+v", got)
			}
		}},
		{name: "no review round", rows: []RetroDeliveryRow{noReview}, covered: true, coverage: [6]int{1, 0, 0, 0, 0, 1}},
		{name: "incomplete history", rows: []RetroDeliveryRow{full()}, coverage: [6]int{1, 1, 1, 1, 1, 1}, check: func(t *testing.T, got RetroFlowReport) {
			if got.Idle.Reason != "the history is incomplete" || got.RepairBusy.Reason != "the history is incomplete" {
				t.Fatalf("incomplete reasons = %+v %+v", got.Idle, got.RepairBusy)
			}
			var text bytes.Buffer
			if err := WriteRetroFlow(&text, got); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text.String(), "not known (the history is incomplete)") || strings.Contains(text.String(), "unknown") {
				t.Fatalf("incomplete text:\n%s", text.String())
			}
		}},
		{name: "seat missing", rows: []RetroDeliveryRow{missingSeat}, covered: true, coverage: [6]int{1, 1, 1, 1, 1, 1}, check: func(t *testing.T, got RetroFlowReport) {
			if got.Idle.Seconds != nil || got.RepairBusy.Seconds != nil || got.Idle.Reason != "a task has no seat name" {
				t.Fatalf("missing seat = %+v %+v", got.Idle, got.RepairBusy)
			}
		}},
		{name: "unknown seat interval", rows: []RetroDeliveryRow{full(), unknownInterval}, covered: true, coverage: [6]int{1, 1, 2, 2, 2, 2}, check: func(t *testing.T, got RetroFlowReport) {
			if got.Idle.Seconds != nil || got.RepairBusy.Seconds != nil || got.Idle.Reason != "another task has an incomplete build or repair interval" || got.RepairBusy.Reason != got.Idle.Reason {
				t.Fatalf("uncertain overlap = %+v %+v", got.Idle, got.RepairBusy)
			}
		}},
		{name: "base root", rows: []RetroDeliveryRow{baseA, baseB}, covered: true, coverage: [6]int{2, 2, 2, 2, 2, 2}, check: func(t *testing.T, got RetroFlowReport) {
			if got.Idle.Seconds == nil || *got.Idle.Seconds != 30*60 || got.RepairBusy.Seconds == nil || *got.RepairBusy.Seconds != 10*60 {
				t.Fatalf("base root overlap = %+v %+v", got.Idle, got.RepairBusy)
			}
		}},
		{name: "zero length targets", rows: []RetroDeliveryRow{zeroLength, unknownInterval}, covered: true, coverage: [6]int{1, 1, 2, 2, 2, 2}, check: func(t *testing.T, got RetroFlowReport) {
			if got.Idle.Seconds == nil || *got.Idle.Seconds != 0 || got.Idle.Reason != "" || got.RepairBusy.Seconds == nil || *got.RepairBusy.Seconds != 0 || got.RepairBusy.Reason != "" {
				t.Fatalf("zero-length overlap = %+v %+v", got.Idle, got.RepairBusy)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: test.covered, Rows: test.rows})
			if got.Total != len(test.rows) || len(got.Stages) != 6 {
				t.Fatalf("report shape = %+v", got)
			}
			for i, stage := range got.Stages {
				if stage.Covered != test.coverage[i] {
					t.Fatalf("%s coverage = %d, want %d", stage.Stage, stage.Covered, test.coverage[i])
				}
			}
			if test.check != nil {
				test.check(t, got)
			}
		})
	}
}

// Review finding: an incomplete release chain does not erase recorded busy intervals.
func TestRetroFlowPartialRowContributesBusyEvidence(t *testing.T) {
	complete := flowRow("a", 0, 30, 90, 100, []retroDeliveryReviewHistory{
		flowReview(1, 40, 50, "fix"), flowReview(2, 70, 80, "pass"),
	})
	partial := flowRow("b", 0, 10, 80, 90, []retroDeliveryReviewHistory{
		flowReview(1, 20, 30, "fix"), flowReview(2, 60, 70, "pass"),
	})
	partial.ReleasedAt = nil
	got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: []RetroDeliveryRow{complete, partial}})
	if got.Idle.Seconds == nil || *got.Idle.Seconds != 30*60 || got.Idle.OfSeconds == nil || *got.Idle.OfSeconds != 40*60 {
		t.Fatalf("seat available = %+v, want 30m of 40m", got.Idle)
	}
	if got.RepairBusy.Seconds == nil || *got.RepairBusy.Seconds != 30*60 || got.RepairBusy.OfSeconds == nil || *got.RepairBusy.OfSeconds != 50*60 {
		t.Fatalf("builder busy = %+v, want 30m of 50m", got.RepairBusy)
	}
}

// Review finding: direct responses without typed verdicts still have distinct handoff rounds.
func TestRetroFlowUntypedDirectRoundsKeepRepairStage(t *testing.T) {
	first := flowReview(0, 10, 20, "")
	first.handoffRound = 1
	second := flowReview(0, 40, 50, "")
	second.handoffRound = 2
	row := flowRow("a", 0, 0, 100, 110, []retroDeliveryReviewHistory{first, second})
	got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: []RetroDeliveryRow{row}})
	if got.Stages[2].MeanSeconds == nil || *got.Stages[2].MeanSeconds != 20*60 || got.Stages[3].MeanSeconds == nil || *got.Stages[3].MeanSeconds != 20*60 {
		t.Fatalf("direct rounds = review %+v repair %+v", got.Stages[2], got.Stages[3])
	}
}

// Review finding: a direct GO and its land-time record are one timed review, not a zero-time round.
func TestRetroFlowDirectGOAndLandRecord(t *testing.T) {
	direct := flowReview(0, 10, 20, "pass")
	direct.requestID, direct.responseID, direct.handoffRound = "req", "resp", 1
	land := retroDeliveryReviewHistory{round: 1, verdict: "pass", reviewer: "reviewer", session: "s", responseID: "land", reviewedAt: flowTime(31)}
	row := flowRow("a", 0, 0, 40, 50, []retroDeliveryReviewHistory{direct, land})
	row.Review = &RetroDeliveryReview{Verdict: "pass", Round: 1, Reviewer: "reviewer", ReviewedAt: flowTime(31), ApprovedAt: &direct.reviewedAt}
	got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: []RetroDeliveryRow{row}})
	if got.Stages[1].MeanSeconds == nil || *got.Stages[1].MeanSeconds != 10*60 || got.Stages[2].MeanSeconds == nil || *got.Stages[2].MeanSeconds != 10*60 || got.Stages[4].MeanSeconds == nil || *got.Stages[4].MeanSeconds != 20*60 {
		t.Fatalf("direct verdict stages = %+v", got.Stages)
	}
}

// PR #3369 review: uncovered history hides the detailed cohort, not known stage evidence.
func TestRetroFlowTextSurvivesIncompleteHistory(t *testing.T) {
	row := flowRow("private-task", 0, 10, 70, 80, []retroDeliveryReviewHistory{
		flowReview(1, 20, 30, "fix"), flowReview(2, 50, 60, "pass"),
	})
	report := RetroDeliveryReport{HistoryCovered: false, HistoryReason: "history_incomplete", Rows: []RetroDeliveryRow{row}}
	report.Flow = buildRetroFlow(report)
	view := RetroView{Since: flowTime(0), Delivery: &report}
	state := Snapshot{}
	var text bytes.Buffer
	if err := state.WriteRetroText(&text, view, "80m"); err != nil {
		t.Fatal(err)
	}
	got := text.String()
	for _, want := range []string{
		"Flow (1 tasks reached the user)",
		"At least 38 % of the time to the user was waiting between recorded steps",
		"    ready: mean 10m (waiting, 1 of 1)",
		"    build: mean 10m (1 of 1)",
		"    review: mean 20m (1 of 1)",
		"    repair: mean 20m (1 of 1)",
		"    merge: mean 10m (waiting, 1 of 1)",
		"    release: mean 10m (waiting, 1 of 1)",
		"ready while the seat was free: not known (the history is incomplete)",
		"repair while the builder was busy: not known (the history is incomplete)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("text does not contain %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"private-task", "s/builder", "author-model", "optimal", "at most", "no queue"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("text contains %q:\n%s", unwanted, got)
		}
	}

	window := RetroWindow{Since: flowTime(0), Until: flowTime(80), Retro: &view}
	var comparison bytes.Buffer
	if err := state.WriteRetroComparison(&comparison, RetroComparison{Current: window, Previous: window}, "80m"); err != nil {
		t.Fatal(err)
	}
	compared := comparison.String()
	if strings.Count(compared, "Flow (1 tasks reached the user)") != 2 || strings.Contains(compared, "private-task") {
		t.Fatalf("comparison must show aggregate flow in both windows without task details:\n%s", compared)
	}
}
