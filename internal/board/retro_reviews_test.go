package board

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func retroReviewSeatFor(t *testing.T, report RetroReviewReport, session, handle string) RetroReviewSeat {
	t.Helper()
	for _, seat := range report.Seats {
		if seat.Session == session && seat.Handle == handle {
			return seat
		}
	}
	t.Fatalf("no review row for %s/%s: %#v", session, handle, report.Seats)
	return RetroReviewSeat{}
}

func TestRetroReviewsDedupCyclesAndKeepEmptyPasses(t *testing.T) {
	state, created, _ := populatedModelHistory(t)
	report, err := state.RetroReviewReport(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	alpha := RetroReviewSeat{
		Session: "alpha", Handle: "alpha-lead", LeadModel: "lead-model",
		LeadModelStatus: ModelDeclaredUnconfirmed, LeadModelAt: created.Add(41 * time.Minute),
		Go: 2, ChangesRequested: 1, Commits: 3, N: 3, DeclaredUnconfirmed: 3,
	}
	beta := RetroReviewSeat{
		Session: "beta", Handle: "beta-lead", LeadModel: "lead-model-b",
		LeadModelStatus: ModelDeclaredUnconfirmed, LeadModelAt: created.Add(51 * time.Minute),
		Go: 1, Commits: 1, N: 1, DeclaredUnconfirmed: 1,
	}
	if !report.Window.Covered || len(report.Seats) != 2 || !reflect.DeepEqual(report.Seats[0], alpha) || !reflect.DeepEqual(report.Seats[1], beta) {
		t.Fatalf("review rows = %#v, window = %+v; want alpha %#v and beta %#v", report.Seats, report.Window, alpha, beta)
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), state.BaseRoot) || strings.Contains(string(data), "native-beta") || strings.Contains(string(data), "unstructured-review-text") {
		t.Fatalf("review JSON contains private source data: %s", data)
	}
	var text strings.Builder
	if err := WriteRetroReviewText(&text, report); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pass = go, fix = changes_requested, takeover = hold", "lead-model (declared_unconfirmed)", "alpha/alpha-lead"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("review text lacks %q:\n%s", want, text.String())
		}
	}
}

func TestRetroReviewsKeepExactSessionAndReviewerUnknown(t *testing.T) {
	state, created, _ := populatedModelHistory(t)
	copied := state.Messages[state.BaseRoot+"#r-alpha"]
	copied.ID = "other-session"
	copied.Key = state.BaseRoot + "#other-session"
	copied.Session = "beta"
	state.Messages[copied.Key] = copied
	report, err := state.RetroReviewReport(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Seats) != 3 {
		t.Fatalf("same-handle sessions were merged: %#v", report.Seats)
	}
	other := retroReviewSeatFor(t, report, "beta", "alpha-lead")
	// A different session in the same base root has no delivery copy. Its
	// reviewer attribution stays visible without verifying the other SHA.
	if other.N != 1 || other.ChangesRequested != 1 || other.Commits != 0 || other.Unknown != 1 ||
		other.LeadModel != "" || other.LeadModelStatus != ModelUnknown || other.LeadModelReason != "seat_not_declared" {
		t.Fatalf("other-session reviewer = %#v", other)
	}
}

func TestRetroReviewsDeduplicatesUnknownSHACycles(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "unknown-model", "alpha", "undeclared-reviewer", "review_response", 10,
		modelHistoryReview("t-missing-one", "pass", 1, false))
	for i, id := range []string{"known-model-1", "known-model-2", "known-model-3"} {
		ctx := modelHistoryReview("t-missing-two", "pass", 1, false)
		ctx["event"] = "reviewed"
		modelHistoryEvent(t, &state, created, id, "alpha", "alpha-lead", "review_response", 11+i, ctx)
	}
	report, err := state.RetroReviewReport(created, created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	unknown := retroReviewSeatFor(t, report, "alpha", "undeclared-reviewer")
	if unknown.N != 1 || unknown.Go != 1 || unknown.Unknown != 1 || unknown.DeclaredUnconfirmed != 0 || unknown.Commits != 0 ||
		unknown.LeadModel != "" || unknown.LeadModelStatus != ModelUnknown || unknown.LeadModelReason != "seat_not_declared" || unknown.LeadModelReason == "review_before_delivery" {
		t.Fatalf("unknown reviewer borrowed worker attribution: %#v", unknown)
	}
	known := retroReviewSeatFor(t, report, "alpha", "alpha-lead")
	if known.N != 1 || known.Go != 1 || known.ChangesRequested != 0 || known.VerdictConflicts != 0 || known.Unknown != 0 || known.DeclaredUnconfirmed != 1 || known.Commits != 0 ||
		known.LeadModel != "lead-model" || !known.LeadModelAt.Equal(created.Add(13*time.Minute)) {
		t.Fatalf("zero-SHA reviews split a semantic cycle or fabricated a commit: %#v", known)
	}
	var text strings.Builder
	if err := WriteRetroReviewText(&text, report); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "unknown (seat_not_declared)") {
		t.Fatalf("review text lacks the reviewer-specific reason: %s", text.String())
	}
}

func TestRetroReviewsUnknownSHAConflictStaysUnselected(t *testing.T) {
	state, created := modelHistoryFixture(t)
	for i, verdict := range []string{"fix", "pass"} {
		ctx := modelHistoryReview("t-unknown-conflict", verdict, 1, false)
		ctx["event"] = "reviewed"
		modelHistoryEvent(t, &state, created, "unknown-conflict-"+strconv.Itoa(i), "alpha", "alpha-lead", "review_response", 10+i, ctx)
	}
	report, err := state.RetroReviewReport(created, created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	row := retroReviewSeatFor(t, report, "alpha", "alpha-lead")
	if row.N != 1 || row.Go != 0 || row.ChangesRequested != 0 || row.Hold != 0 || row.VerdictConflicts != 1 || row.Commits != 0 {
		t.Fatalf("zero-SHA conflict chose an outcome or counted cycles twice: %#v", row)
	}
}

func TestRetroReviewsRejectVerdictConflict(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("e", 40)
	modelHistoryEvent(t, &state, created, "conflicted-delivery", "alpha", "alpha-1", "handoff", 10,
		modelHistoryDelivery("t-conflicted", sha, "S"))
	for i, verdict := range []string{"fix", "pass", "fix"} {
		modelHistoryEvent(t, &state, created, "conflicted-review-"+strconv.Itoa(i), "alpha", "alpha-lead", "review_response", 11+i,
			modelHistoryReview("t-conflicted", verdict, 1, false))
	}
	modelHistoryEvent(t, &state, created, "conflicted-review-fix-later", "alpha", "alpha-lead", "review_response", 14,
		modelHistoryReview("t-conflicted", "fix", 1, false))
	report, err := state.RetroReviewReport(created, created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	row := retroReviewSeatFor(t, report, "alpha", "alpha-lead")
	if row.N != 1 || row.Go != 0 || row.ChangesRequested != 0 || row.Hold != 0 || row.VerdictConflicts != 1 || row.Commits != 1 ||
		!row.LeadModelAt.Equal(created.Add(14*time.Minute)) {
		t.Fatalf("conflicting verdict selected a winner or was counted independently: %#v", row)
	}
}

func TestRetroReviewsCohortBoundsAreHalfOpen(t *testing.T) {
	state, created, _ := populatedModelHistory(t)
	current, err := state.RetroReviewReport(created.Add(35*time.Minute), created.Add(41*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	row := retroReviewSeatFor(t, current, "alpha", "alpha-lead")
	if len(current.Seats) != 1 || row.N != 1 || row.Go != 1 || row.ChangesRequested != 0 || row.Commits != 1 {
		t.Fatalf("current cohort contains a review at its exclusive end: %#v", current)
	}
	previous, err := state.RetroReviewReport(created.Add(10*time.Minute), created.Add(35*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	row = retroReviewSeatFor(t, previous, "alpha", "alpha-lead")
	if len(previous.Seats) != 1 || row.N != 1 || row.Go != 0 || row.ChangesRequested != 1 || row.Commits != 1 {
		t.Fatalf("previous cohort contains a review at current start or loses deduplication: %#v", previous)
	}
}

func TestRetroReviewsAssignCyclesByFirstReview(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("e", 40)
	modelHistoryEvent(t, &state, created, "cohort-delivery", "alpha", "alpha-1", "handoff", 10,
		modelHistoryDelivery("t-cross-window", sha, "S"))
	for i, verdict := range []string{"fix", "pass"} {
		ctx := modelHistoryReview("t-cross-window", verdict, 1, false)
		ctx["event"] = "reviewed"
		modelHistoryEvent(t, &state, created, "cohort-review-"+strconv.Itoa(i), "alpha", "alpha-lead", "review_response", 20+20*i, ctx)
	}
	full, err := state.RetroReviewReport(created.Add(10*time.Minute), created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	fullRow := retroReviewSeatFor(t, full, "alpha", "alpha-lead")
	if fullRow.N != 1 || fullRow.VerdictConflicts != 1 || fullRow.Commits != 1 {
		t.Fatalf("full-window cycle = %#v", fullRow)
	}
	first, err := state.RetroReviewReport(created.Add(10*time.Minute), created.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	firstRow := retroReviewSeatFor(t, first, "alpha", "alpha-lead")
	if firstRow.N != 1 || firstRow.ChangesRequested != 1 || firstRow.Go != 0 || firstRow.VerdictConflicts != 0 {
		t.Fatalf("first-review cohort = %#v", firstRow)
	}
	later, err := state.RetroReviewReport(created.Add(30*time.Minute), created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(later.Seats) != 0 {
		t.Fatalf("one cycle was counted in two cohorts: %#v", later.Seats)
	}
}

// Regression (#2158 review): late delivery-quality evidence must not reopen
// a retro cycle whose first review is inside the window.
func TestRetroReviewsExcludeLateDeliveryQualityEvidence(t *testing.T) {
	state, created := modelHistoryFixture(t)
	since, until := created.Add(10*time.Minute), created.Add(30*time.Minute)
	modelHistoryEvent(t, &state, created, "late-delivery", "alpha", "alpha-1", "handoff", 10,
		modelHistoryDelivery("t-late-review", strings.Repeat("e", 40), "S"))
	modelHistoryEvent(t, &state, created, "late-fix", "alpha", "alpha-lead", "review_response", 20,
		modelHistoryReview("t-late-review", "fix", 1, false, modelHistoryTag("X1", "high", true)))
	// A redelivery gives the late pass a fresh model review cycle. Retro keys
	// both reviews to the same task, SHA, and round if the cutoff is removed.
	modelHistoryEvent(t, &state, created, "late-redelivery", "alpha", "alpha-1", "handoff", 35,
		modelHistoryDelivery("t-late-review", strings.Repeat("e", 40), "S"))
	modelHistoryEvent(t, &state, created, "late-pass", "alpha", "alpha-lead", "review_response", 40,
		modelHistoryReview("t-late-review", "pass", 1, false, modelHistoryTag("X2", "low", true)))

	history, err := state.ModelHistory(since, until)
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Report.Models) != 1 || history.Report.Models[0].Tasks.Delivered != 1 || history.Report.Models[0].Tasks.AwaitingReview != 0 {
		t.Fatalf("late review did not settle the delivery cohort: %+v", history.Report.Models)
	}
	counts := map[string]int{}
	for _, miss := range history.Report.Models[0].Tagged {
		counts[miss.Miss] = miss.Count
	}
	if counts["X1"] != 1 || counts["X2"] != 1 {
		t.Fatalf("delivery quality lost late findings: %+v", history.Report.Models[0].Tagged)
	}

	report, err := state.RetroReviewReport(since, until)
	if err != nil {
		t.Fatal(err)
	}
	row := retroReviewSeatFor(t, report, "alpha", "alpha-lead")
	if row.N != 1 || row.ChangesRequested != 1 || row.Go != 0 || row.VerdictConflicts != 0 {
		t.Fatalf("late review changed the retro cycle: %#v", row)
	}
}

func TestRetroReviewsErrorReturnsUnknownSeats(t *testing.T) {
	report, err := (Snapshot{}).RetroReviewReport(time.Time{}, time.Time{})
	if err == nil || report.Seats != nil {
		t.Fatalf("invalid window returned an error=%v and measured rows=%#v", err, report.Seats)
	}
}

func TestRetroReviewsIncompleteHistoryIsUnknown(t *testing.T) {
	state, created, _ := populatedModelHistory(t)
	for i := range state.Input.Results {
		if state.Input.Results[i].Name == "amq-history" {
			state.Input.Results[i].Result.ReadFailed = true
		}
	}
	report, err := state.RetroReviewReport(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if report.Seats != nil || report.Window.UnknownCode != "history_incomplete" {
		t.Fatalf("incomplete history became measured or zero review data: %#v", report)
	}
}

func TestRetroReviewsRequireOneVerifiedPrecedingSHA(t *testing.T) {
	tests := []struct {
		name       string
		secondSHA  string
		secondTime int
	}{
		{name: "delivery at review timestamp", secondTime: 10},
		{name: "distinct same-time deliveries", secondSHA: strings.Repeat("f", 40), secondTime: 11},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			firstSHA := strings.Repeat("e", 40)
			modelHistoryEvent(t, &state, created, "first-delivery", "alpha", "alpha-1", "handoff", 10,
				modelHistoryDelivery("t-candidate", firstSHA, "S"))
			if test.secondSHA != "" {
				modelHistoryEvent(t, &state, created, "second-delivery", "alpha", "alpha-1", "handoff", 10,
					modelHistoryDelivery("t-candidate", test.secondSHA, "S"))
			}
			ctx := modelHistoryReview("t-candidate", "pass", 1, false)
			ctx["event"] = "reviewed"
			modelHistoryEvent(t, &state, created, "review", "alpha", "alpha-lead", "review_response", test.secondTime, ctx)
			report, err := state.RetroReviewReport(created, created.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			row := retroReviewSeatFor(t, report, "alpha", "alpha-lead")
			if row.N != 1 || row.Go != 1 || row.Commits != 0 {
				t.Fatalf("review counted an unverified candidate SHA: %#v", row)
			}
		})
	}
}

// A live team record in this fixture declares model-a. The export must use
// only the declaration in the published roster, even for the same seat.
func TestPublishedMetricsHistoryIgnoresLiveTeam(t *testing.T) {
	s, created := modelHistoryFixture(t)
	s.Usage, s.ModelObservations = nil, nil
	s.Input.Results[0].Result.Roster[0].Model = "published-model"
	modelHistoryEvent(t, &s, created, "delivery", "alpha", "alpha-1", "handoff", 5, modelHistoryDelivery("work", strings.Repeat("a", 40), "S"), "task:work")
	modelHistoryEvent(t, &s, created, "review", "alpha", "alpha-lead", "review_response", 6, modelHistoryReview("work", "pass", 1, false))
	_, reviews, models, err := s.PublishedMetricsHistory(created, created.Add(time.Hour), DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if len(models.Models) != 1 || models.Models[0].Model != "published-model" || models.Models[0].Tasks.Delivered != 1 || models.Models[0].Rates.FirstPass == nil || *models.Models[0].Rates.FirstPass != 1 || models.Models[0].CostPerAccepted.USD != nil {
		t.Fatalf("model rows: %+v", models.Models)
	}
	if len(reviews.Seats) != 1 || reviews.Seats[0].Go != 1 || reviews.Seats[0].Handle != "alpha-lead" {
		t.Fatalf("review rows: %+v", reviews.Seats)
	}
	s.Input.Results[0].Result.Roster[0].Model = ""
	_, _, missing, err := s.PublishedMetricsHistory(created, created.Add(time.Hour), DefaultConfig())
	if err != nil || len(missing.Models) != 0 {
		t.Fatalf("consulted a live declaration: %+v, %v", missing.Models, err)
	}
}
