package board

import (
	"encoding/json"
	"math"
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
	return retroDeliveryReviewHistory{round: round, requestedAt: flowTime(requested), reviewedAt: flowTime(responded), verdict: verdict,
		reviewer: "reviewer", session: "s"}
}

func flowRow(id string, ready, started, merged, released int, reviews []retroDeliveryReviewHistory) RetroDeliveryRow {
	return RetroDeliveryRow{Task: id, DeliveryEventID: "d-" + id, Session: "s", Seat: "builder", Model: "author-model",
		ReadyAt: flowAt(ready), StartedAt: flowAt(started), MergedAt: flowAt(merged), ReleasedAt: flowAt(released),
		historyReviews: reviews}
}

func TestRetroFlowWorkedExampleSeparatesOperationsFromWaiting(t *testing.T) {
	rows := []RetroDeliveryRow{
		flowRow("a", 0, 10, 70, 80, []retroDeliveryReviewHistory{flowReview(1, 20, 30, "fix"), flowReview(2, 50, 60, "pass")}),
		flowRow("b", 0, 35, 65, 75, []retroDeliveryReviewHistory{flowReview(1, 45, 55, "pass")}),
	}
	got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: rows})
	assertFlowMean := func(name string, metric RetroFlowDuration, want float64) {
		t.Helper()
		if metric.MeanSeconds == nil || math.Abs(*metric.MeanSeconds-want*60) > 0.001 || metric.Covered != 2 || metric.Total != 2 {
			t.Fatalf("%s = %+v, want %.0f seconds over 2/2", name, metric, want*60)
		}
	}
	assertFlowMean("actual", got.Actual, 77.5)
	assertFlowMean("no wait", got.NoWait, 35)
	if got.Scheduling.TotalSeconds != 45*60 || got.Scheduling.SeatAvailableSeconds == nil || *got.Scheduling.SeatAvailableSeconds != 30*60 || got.Scheduling.Covered != 2 {
		t.Fatalf("scheduling = %+v, want 45m total and 30m with no other build/repair", got.Scheduling)
	}
	if got.Repair.TotalSeconds != 20*60 || got.Repair.BuilderBusySeconds == nil || *got.Repair.BuilderBusySeconds != 10*60 || got.Repair.Covered != 2 {
		t.Fatalf("repair = %+v, want 20m total and 10m builder-busy overlap", got.Repair)
	}
	if len(got.Stages) != 6 {
		t.Fatalf("stages = %+v", got.Stages)
	}
	for _, stage := range got.Stages {
		if stage.ShareOfWait == nil {
			t.Fatalf("nil wait share for %+v", stage)
		}
		switch stage.Stage {
		case "scheduling":
			if math.Abs(*stage.ShareOfWait-45.0/85) > 0.0001 {
				t.Fatalf("%s share = %v, want 45/85", stage.Stage, *stage.ShareOfWait)
			}
		case "merge", "release":
			if math.Abs(*stage.ShareOfWait-20.0/85) > 0.0001 {
				t.Fatalf("%s share = %v, want 20/85", stage.Stage, *stage.ShareOfWait)
			}
		default:
			if *stage.ShareOfWait != 0 {
				t.Fatalf("%s wait share = %v, want recorded-operation zero", stage.Stage, *stage.ShareOfWait)
			}
		}
	}
}

func TestRetroFlowMissingEvidenceStaysUnknown(t *testing.T) {
	row := flowRow("a", 0, 10, 70, 80, []retroDeliveryReviewHistory{flowReview(1, 20, 30, "pass")})
	row.StartedAt = nil
	got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: []RetroDeliveryRow{row}})
	if got.Actual.MeanSeconds == nil || *got.Actual.MeanSeconds != 80*60 || got.Actual.Covered != 1 {
		t.Fatalf("actual = %+v, want released ready-to-user time", got.Actual)
	}
	if got.NoWait.MeanSeconds != nil || got.NoWait.Covered != 0 || got.NoWait.Total != 1 {
		t.Fatalf("no wait = %+v, want unknown rather than zero", got.NoWait)
	}
	if got.Scheduling.Covered != 0 || got.Scheduling.TotalSeconds != 0 || got.Scheduling.SeatAvailableSeconds != nil {
		t.Fatalf("scheduling = %+v, want no covered scheduling interval", got.Scheduling)
	}
	if len(got.Stages) != 0 {
		t.Fatalf("stages = %+v, want none without a fully covered row", got.Stages)
	}
}

func TestRetroFlowStrictReviewerPairingNeedsQualifiedAuthorAndReviewer(t *testing.T) {
	rows := []RetroDeliveryRow{}
	for i := 0; i < 8; i++ {
		rows = append(rows,
			RetroDeliveryRow{historyReviews: []retroDeliveryReviewHistory{{round: 1, verdict: "pass", reviewer: "builder", session: "s"}}},
			RetroDeliveryRow{historyReviews: []retroDeliveryReviewHistory{{round: 1, verdict: map[bool]string{true: "fix", false: "pass"}[i < 4], reviewer: "reviewer", session: "s"}}},
		)
	}
	target := flowRow("target", 0, 0, 20, 20, []retroDeliveryReviewHistory{flowReview(1, 0, 20, "pass")})
	rows = append(rows, target)
	got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: rows})
	if got.Reviewers.Strict != 1 || got.Reviewers.Covered != 1 || got.Reviewers.Total != len(rows) || got.Reviewers.Share == nil || *got.Reviewers.Share != 1 {
		t.Fatalf("reviewer pairing = %+v, want one covered strict pairing", got.Reviewers)
	}
	rows[len(rows)-1].Seat = "unqualified-author"
	got = buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: rows})
	if got.Reviewers.Covered != 0 || got.Reviewers.Share != nil {
		t.Fatalf("unqualified author pairing = %+v, want unknown", got.Reviewers)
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
	if got.Repair.TotalSeconds != 20*60 {
		t.Fatalf("repair = %v, want 20m between direct handoffs", got.Repair.TotalSeconds)
	}
	for _, stage := range got.Stages {
		if stage.Stage == "review" && stage.TotalSeconds != 20*60 {
			t.Fatalf("review = %v, want two separate 10m rounds", stage.TotalSeconds)
		}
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
	if got.Scheduling.SeatAvailableSeconds == nil || *got.Scheduling.SeatAvailableSeconds != 20*60 {
		t.Fatalf("seat available = %v, want 20m outside partial row's build", got.Scheduling.SeatAvailableSeconds)
	}
	if got.Repair.BuilderBusySeconds == nil || *got.Repair.BuilderBusySeconds != 10*60 {
		t.Fatalf("builder busy = %v, want 10m overlap with partial row's repair", got.Repair.BuilderBusySeconds)
	}
}

// Review finding: incomplete history withholds findings instead of serializing zero evidence.
func TestRetroFlowIncompleteHistoryWithholdsFindings(t *testing.T) {
	got := buildRetroFlow(RetroDeliveryReport{Rows: []RetroDeliveryRow{flowRow("a", 0, 0, 20, 20, nil)}})
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"post_delivery_findings":null`) {
		t.Fatalf("findings = %s, want null with incomplete history", encoded)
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
	if got.NoWait.Covered != 1 || got.NoWait.MeanSeconds == nil || *got.NoWait.MeanSeconds != 20*60 {
		t.Fatalf("no wait = %+v, want direct handoff's 20m", got.NoWait)
	}
}

// Review finding: duplicated final direct/land verdicts do not qualify a strictness cohort early.
func TestRetroFlowStrictnessDeduplicatesDirectLandVerdict(t *testing.T) {
	rows := make([]RetroDeliveryRow, 4)
	for i := range rows {
		direct := flowReview(0, 10, 20, "pass")
		direct.reviewer = "aaa"
		direct.requestID, direct.responseID, direct.handoffRound = "req", "resp", 1
		land := retroDeliveryReviewHistory{round: 1, verdict: "pass", reviewer: "aaa", session: "s", responseID: "land", reviewedAt: flowTime(31)}
		rows[i] = flowRow(string(rune('a'+i)), 0, 0, 40, 50, []retroDeliveryReviewHistory{direct, land})
		rows[i].Review = &RetroDeliveryReview{Verdict: "pass", Round: 1, Reviewer: "aaa", ReviewedAt: flowTime(31), ApprovedAt: &direct.reviewedAt}
	}
	for i := 0; i < 8; i++ {
		row := flowRow(string(rune('k'+i)), 0, 0, 40, 50, []retroDeliveryReviewHistory{{round: 1, verdict: "pass", reviewer: "builder", session: "s"}})
		row.Session, row.Seat = "other", "other"
		rows = append(rows, row)
	}
	if got := retroFlowReviewerPairing(rows); got.Covered != 0 {
		t.Fatalf("four logical verdicts qualified reviewer cohort: %+v", got)
	}
}

// Review finding: unknown seat identities cannot prove same-seat overlap.
func TestRetroFlowUnknownSeatWithholdsOverlap(t *testing.T) {
	first := flowRow("a", 0, 0, 30, 40, []retroDeliveryReviewHistory{flowReview(1, 10, 20, "pass")})
	second := flowRow("b", 0, 5, 35, 45, []retroDeliveryReviewHistory{flowReview(1, 15, 25, "pass")})
	first.Seat, second.Seat = "", ""
	got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: []RetroDeliveryRow{first, second}})
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"seat_available_seconds":null`) || !strings.Contains(string(encoded), `"builder_busy_seconds":null`) {
		t.Fatalf("unknown-seat overlap = %s, want null availability and busy seconds", encoded)
	}
}

// Review finding: an empty session is the known base root, not an unknown builder.
func TestRetroFlowBaseRootSeatHasOverlapEvidence(t *testing.T) {
	rows := []RetroDeliveryRow{
		flowRow("a", 0, 10, 70, 80, []retroDeliveryReviewHistory{flowReview(1, 20, 30, "fix"), flowReview(2, 50, 60, "pass")}),
		flowRow("b", 0, 35, 65, 75, []retroDeliveryReviewHistory{flowReview(1, 45, 55, "pass")}),
	}
	rows[0].Session, rows[1].Session = "", ""
	got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: rows})
	if got.Scheduling.SeatAvailableSeconds == nil || *got.Scheduling.SeatAvailableSeconds != 30*60 {
		t.Fatalf("base-root availability = %v, want 30m", got.Scheduling.SeatAvailableSeconds)
	}
	if got.Repair.BuilderBusySeconds == nil || *got.Repair.BuilderBusySeconds != 10*60 {
		t.Fatalf("base-root busy overlap = %v, want 10m", got.Repair.BuilderBusySeconds)
	}
}

func TestRetroFlowWithoutWaitHasNoRecoverableShare(t *testing.T) {
	row := flowRow("a", 0, 0, 20, 20, []retroDeliveryReviewHistory{flowReview(1, 10, 20, "pass")})
	got := buildRetroFlow(RetroDeliveryReport{HistoryCovered: true, Rows: []RetroDeliveryRow{row}})
	for _, stage := range got.Stages {
		if stage.ShareOfWait != nil {
			t.Fatalf("%s share = %v, want nil when actual equals no-wait", stage.Stage, *stage.ShareOfWait)
		}
	}
}
