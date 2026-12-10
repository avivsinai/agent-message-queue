package board

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func qualityChangeAtWindow(message Message, window ModelsWindow) Message {
	seconds := window.Until.Sub(window.Since) / time.Second
	message.Context["baseline_since"] = window.Since.Add(-time.Duration(seconds) * time.Second).Format(time.RFC3339)
	message.Context["baseline_until"] = window.Since.Format(time.RFC3339)
	message.Context["started"] = window.Since.Format(time.RFC3339)
	message.Context["window_seconds"] = float64(seconds)
	message.Context["baseline_rate"] = 0.75
	return message
}

func TestAttachQualityChangeDoesNotUseExactReportRows(t *testing.T) {
	model := modelsFixture(t)
	report := *model.Models
	change := qualityChangeAtWindow(qualityChangeMessage("change", report.Window.Since), report.Window)
	state := requestSnapshot(change)
	if err := state.AttachQualityChange(&report, report.Window.Until); err != nil {
		t.Fatal(err)
	}
	got := report.QualityChange
	if got == nil || got.Current.Verified || got.Current.Rate != nil || got.Current.N != 0 || got.TasksSinceStart != 0 || got.ReviewDue {
		t.Fatalf("quality evaluation = %+v", got)
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Quality change: example/large X1 · unknown -> unknown", "Recorded baseline: 75% (30 findings / 40 settled tasks)", "verified false", "Comparison unknown."} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("Models text lacks %q:\n%s", want, text.String())
		}
	}
	report.Models[0].Tasks.AwaitingReview = 4
	if err := state.AttachQualityChange(&report, report.Window.Until); err != nil {
		t.Fatal(err)
	}
	if got := report.QualityChange; got == nil || got.Current.N != 0 || got.TasksSinceStart != 0 || got.Current.Rate != nil || got.Current.Verified || got.ReviewDue {
		t.Fatalf("quality change included awaiting-review tasks: %+v", got)
	}
}

func TestModelsTextShowsMissRateAboveOneHundredPercent(t *testing.T) {
	rate := 31.0 / 30.0
	report := ModelsReport{QualityChange: &QualityChangeEvaluation{
		Change:  QualityChange{Model: "example/large", Miss: "X1", BaselineRate: rate, BaselineN: 30},
		Current: QualityMeasurement{Rate: &rate, N: 30},
	}}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(text.String(), "103.3% (31 findings / 30 settled tasks)"); got != 2 {
		t.Fatalf("miss-rate counts = %d, want baseline and current:\n%s", got, text.String())
	}
}

func TestAttachQualityChangeReadsItsOwnHistoryWindow(t *testing.T) {
	state, created := modelHistoryFixture(t)
	started := created.Add(10 * time.Minute)
	modelHistoryEvent(t, &state, created, "delivery", "alpha", "alpha-1", "handoff", 30,
		modelHistoryDelivery("t-example", strings.Repeat("a", 40), "S"), "task:t-example")
	modelHistoryEvent(t, &state, created, "review", "alpha", "alpha-lead", "review_response", 31,
		modelHistoryReview("t-example", "fix", 1, false, modelHistoryTag("X1", "high", true)), "task:t-example")
	modelHistoryEvent(t, &state, created, "review-final", "alpha", "alpha-lead", "review_response", 32,
		modelHistoryReview("t-example", "pass", 2, false, modelHistoryTag("X1", "high", true)), "task:t-example")
	modelHistoryEvent(t, &state, created, "after-window", "alpha", "alpha-1", "handoff", 10+14*24*60+30,
		modelHistoryDelivery("t-after", strings.Repeat("b", 40), "S"), "task:t-after")
	change := qualityChangeMessage("change", started)
	change.Context["model"] = " Anthropic/Model-A [tag] "
	change.Context["baseline_since"] = started.Add(-80 * time.Minute).Format(time.RFC3339Nano)
	change.Context["baseline_until"] = started.Format(time.RFC3339Nano)
	change.Context["started"] = started.Format(time.RFC3339Nano)
	change.Context["window_seconds"] = 4800.0
	state.Messages[change.Key] = change
	early := ModelsReport{}
	if err := state.AttachQualityChange(&early, started); err != nil {
		t.Fatal(err)
	}
	if early.QualityChange == nil || early.QualityChange.Current.N != 0 || early.QualityChange.ReviewDue {
		t.Fatalf("clock-skew evaluation = %+v", early.QualityChange)
	}
	now := started.Add(14*24*time.Hour + time.Hour)
	report := ModelsReport{Schema: 1, Generated: now, Window: ModelsWindow{Since: now.Add(-time.Hour), Until: now, Covered: true}, Models: []ModelQuality{}}
	if err := state.AttachQualityChange(&report, now); err != nil {
		t.Fatal(err)
	}
	got := report.QualityChange
	if got == nil || !got.Current.Verified || got.Current.Rate == nil || *got.Current.Rate != 2 || got.Current.N != 1 || got.TasksSinceStart != 1 {
		t.Fatalf("quality evaluation = %+v", got)
	}
}

func qualityChangeCohort(t *testing.T, deliver, settle []int) (Snapshot, time.Time) {
	t.Helper()
	state, started := modelHistoryFixture(t)
	for i := range deliver {
		task := fmt.Sprintf("quality-%02d", i)
		modelHistoryEvent(t, &state, started, fmt.Sprintf("quality-d-%02d", i), "alpha", "alpha-1", "handoff", deliver[i],
			modelHistoryDelivery(task, strings.Repeat("a", 40), "S"), "task:"+task)
		if settle[i] >= 0 {
			modelHistoryEvent(t, &state, started, fmt.Sprintf("quality-r-%02d", i), "alpha", "alpha-lead", "review_response", settle[i],
				modelHistoryReview(task, "pass", 1, false), "task:"+task)
		}
	}
	change := qualityChangeMessage("change", started)
	change.Context["model"] = "model-a"
	state.Messages[change.Key] = change
	return state, started
}

// Regression: F1/F2 review of 88826bbf; due does not close the window.
func TestAttachQualityChangeKeepsFixedWindowWhenReviewIsDue(t *testing.T) {
	var deliver, settle []int
	for i := 1; i <= 30; i++ {
		deliver, settle = append(deliver, 60*i), append(settle, 60*i+5)
	}
	state, started := qualityChangeCohort(t, deliver, settle)
	report := ModelsReport{}
	if err := state.AttachQualityChange(&report, started.Add(47*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := report.QualityChange
	if got == nil || !got.ReviewDue || got.Current.Verified || got.Current.Rate != nil || got.Current.N != 30 || got.TasksSinceStart != 30 || !got.Current.Until.Equal(started.Add(48*time.Hour)) {
		t.Fatalf("hour-47 quality evaluation = %+v", got)
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Review due at 30 settled tasks (30 so far)", "current rate verified after", "record no rate before then"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("due-but-open text lacks %q:\n%s", want, text.String())
		}
	}
	if got := strings.Count(text.String(), "Review due"); got != 1 {
		t.Errorf("due-but-open text repeats the cue %d times:\n%s", got, text.String())
	}
}

// Regression: F1 review of 88826bbf; a 31st in-window task counts.
func TestAttachQualityChangeFixedWindowIncludesThirtyFirstTask(t *testing.T) {
	var deliver, settle []int
	for i := 1; i <= 30; i++ {
		deliver, settle = append(deliver, 60*i), append(settle, 60*i+5)
	}
	deliver, settle = append(deliver, 47*60+10), append(settle, 47*60+20)
	state, started := qualityChangeCohort(t, deliver, settle)
	report := ModelsReport{}
	if err := state.AttachQualityChange(&report, started.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := report.QualityChange
	if got == nil || !got.Current.Verified || got.Current.N != 31 || got.TasksSinceStart != 31 || !got.Current.Until.Equal(started.Add(48*time.Hour)) {
		t.Fatalf("fixed-window quality evaluation = %+v", got)
	}
}

// Regression: F2 review of 88826bbf; only settled tasks make review due.
func TestAttachQualityChangeCountsSettledTasksForReviewDue(t *testing.T) {
	var deliver, settle []int
	for i := 1; i <= 30; i++ {
		deliver, settle = append(deliver, 10*i), append(settle, 10*i+5)
	}
	settle[29] = -1
	state, started := qualityChangeCohort(t, deliver, settle)
	report := ModelsReport{}
	if err := state.AttachQualityChange(&report, started.Add(10*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := report.QualityChange
	if got == nil || got.ReviewDue || got.TasksSinceStart != 29 || got.Current.N != 29 || got.PendingReviews != 1 {
		t.Fatalf("partly settled quality evaluation = %+v", got)
	}
}

func TestAttachQualityChangeToleratesOneUnsettledTask(t *testing.T) {
	state, started := modelHistoryFixture(t)
	for i := 1; i <= 30; i++ {
		task := fmt.Sprintf("t-%02d", i)
		modelHistoryEvent(t, &state, started, fmt.Sprintf("d-%02d", i), "alpha", "alpha-1", "handoff", 4*i,
			modelHistoryDelivery(task, strings.Repeat("a", 40), "S"), "task:"+task)
		if i < 30 {
			modelHistoryEvent(t, &state, started, fmt.Sprintf("r-%02d", i), "alpha", "alpha-lead", "review_response", 4*i+5,
				modelHistoryReview(task, "fix", 1, false, modelHistoryTag("X1", "high", true)), "task:"+task)
			modelHistoryEvent(t, &state, started, fmt.Sprintf("f-%02d", i), "alpha", "alpha-lead", "review_response", 4*i+6,
				modelHistoryReview(task, "pass", 2, false), "task:"+task)
		}
	}
	change := qualityChangeMessage("change", started)
	change.Context["model"] = "model-a"
	state.Messages[change.Key] = change
	now := started.Add(2*time.Hour + 3*time.Minute)
	report := ModelsReport{}
	if err := state.AttachQualityChange(&report, now); err != nil {
		t.Fatal(err)
	}
	got := report.QualityChange
	if got == nil || got.Current.Verified || got.Current.Rate != nil || got.Current.N != 29 || got.TasksSinceStart != 29 || got.ReviewDue || got.PendingReviews != 1 || !got.Current.Until.Equal(started.Add(48*time.Hour)) {
		t.Fatalf("open quality evaluation = %+v", got)
	}
	exactHistory, err := state.ModelHistory(started, now)
	if err != nil {
		t.Fatal(err)
	}
	exactReport := exactHistory.Report
	if err := state.AttachQualityChange(&exactReport, now); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(exactReport.QualityChange, got) {
		t.Fatalf("exact report changed quality evaluation: report = %+v, history = %+v", exactReport.QualityChange, got)
	}
	report = ModelsReport{}
	if err := state.AttachQualityChange(&report, started.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "Current in progress (waiting for 1 reviews)") {
		t.Fatalf("waiting text = %s", text.String())
	}
	report = ModelsReport{}
	if err := state.AttachQualityChange(&report, started.Add(48*time.Hour).Add(qualityChangeReviewGrace)); err != nil {
		t.Fatal(err)
	}
	text.Reset()
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	if !report.QualityChange.Current.Verified || report.QualityChange.Current.Rate == nil || *report.QualityChange.Current.Rate != 1 || !strings.Contains(text.String(), "100% (29 findings / 29 settled tasks) (1 not settled)") {
		t.Fatalf("tolerated unsettled task = %+v, text = %s", report.QualityChange, text.String())
	}
	encoded, err := json.Marshal(report.QualityChange)
	if err != nil || !strings.Contains(string(encoded), `"pending_reviews":1`) {
		t.Fatalf("pending reviews JSON = %s, err = %v", encoded, err)
	}
	modelHistoryEvent(t, &state, started, "r-30", "alpha", "alpha-lead", "review_response", 125,
		modelHistoryReview("t-30", "fix", 1, false, modelHistoryTag("X1", "high", true)), "task:t-30")
	modelHistoryEvent(t, &state, started, "f-30", "alpha", "alpha-lead", "review_response", 126,
		modelHistoryReview("t-30", "pass", 2, false), "task:t-30")
	report = ModelsReport{}
	if err := state.AttachQualityChange(&report, started.Add(2*time.Hour+7*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got = report.QualityChange
	if got == nil || got.Current.Verified || got.Current.Rate != nil || got.Current.N != 30 || got.TasksSinceStart != 30 || !got.ReviewDue || !got.Current.Until.Equal(started.Add(48*time.Hour)) {
		t.Fatalf("due-but-open quality evaluation = %+v", got)
	}
}

func TestAttachQualityChangeRecomputesSettledBaseline(t *testing.T) {
	state, baselineSince := modelHistoryFixture(t)
	started := baselineSince.Add(90 * time.Minute)
	for i := 1; i <= 10; i++ {
		task := fmt.Sprintf("baseline-%02d", i)
		modelHistoryEvent(t, &state, baselineSince, fmt.Sprintf("bd-%02d", i), "alpha", "alpha-1", "handoff", i,
			modelHistoryDelivery(task, strings.Repeat("a", 40), "S"), "task:"+task)
		if i == 10 {
			continue
		}
		reviewAt, finalAt := 100+i, 110+i
		if i <= 7 {
			reviewAt, finalAt = 20+i, 30+i
		}
		modelHistoryEvent(t, &state, baselineSince, fmt.Sprintf("br-%02d", i), "alpha", "alpha-lead", "review_response", reviewAt,
			modelHistoryReview(task, "fix", 1, false, modelHistoryTag("X1", "high", true)), "task:"+task)
		modelHistoryEvent(t, &state, baselineSince, fmt.Sprintf("bf-%02d", i), "alpha", "alpha-lead", "review_response", finalAt,
			modelHistoryReview(task, "pass", 2, false), "task:"+task)
	}
	modelHistoryEvent(t, &state, baselineSince, "current-delivery", "alpha", "alpha-1", "handoff", 130,
		modelHistoryDelivery("current", strings.Repeat("b", 40), "S"), "task:current")
	modelHistoryEvent(t, &state, baselineSince, "current-review", "alpha", "alpha-lead", "review_response", 131,
		modelHistoryReview("current", "fix", 1, false, modelHistoryTag("X1", "high", true)), "task:current")
	modelHistoryEvent(t, &state, baselineSince, "current-final", "alpha", "alpha-lead", "review_response", 132,
		modelHistoryReview("current", "pass", 2, false), "task:current")
	change := qualityChangeMessage("change", started)
	change.Context["model"] = "model-a"
	change.Context["baseline_since"] = baselineSince.Format(time.RFC3339Nano)
	change.Context["baseline_rate"] = 0.7
	change.Context["baseline_n"] = 10.0
	change.Context["window_seconds"] = 5400.0
	state.Messages[change.Key] = change
	early := ModelsReport{}
	if err := state.AttachQualityChange(&early, started.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if early.QualityChange.Baseline.Rate != nil || early.QualityChange.Baseline.Verified || !early.QualityChange.Baseline.waitingReviews || early.QualityChange.Baseline.pendingReviews != 1 {
		t.Fatalf("baseline did not wait for its unsettled task: %+v", early.QualityChange.Baseline)
	}
	var earlyText strings.Builder
	if err := WriteModelsText(&earlyText, Model{Models: &early}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(earlyText.String(), "Baseline in progress (waiting for 1 reviews)") {
		t.Fatalf("baseline waiting text = %s", earlyText.String())
	}
	report := ModelsReport{}
	if err := state.AttachQualityChange(&report, started.Add(QualityChangeMaxAge+time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := report.QualityChange
	if got == nil || !got.Baseline.Verified || got.Baseline.Rate == nil || *got.Baseline.Rate != 1 || got.Baseline.N != 9 ||
		!got.Current.Verified || got.Current.Rate == nil || *got.Current.Rate != 1 || got.Current.N != 1 || got.PendingReviews != 0 {
		t.Fatalf("recomputed quality evaluation = %+v", got)
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"100% (9 findings / 9 settled tasks) (1 not settled) -> 100% (1 finding / 1 settled task)", "Recorded baseline: 70% (7 findings / 10 settled tasks)"} {
		if !strings.Contains(text.String(), want) {
			t.Fatalf("baseline text lacks %q: %s", want, text.String())
		}
	}
	state.HistoryBaseline = baselineSince.Add(time.Minute)
	report = ModelsReport{}
	if err := state.AttachQualityChange(&report, started.Add(QualityChangeMaxAge+time.Hour)); err != nil {
		t.Fatal(err)
	}
	text.Reset()
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	if report.QualityChange.Baseline.Verified || report.QualityChange.Baseline.Rate != nil || report.QualityChange.Baseline.Complete ||
		!strings.Contains(text.String(), "unknown -> 100% (1 finding / 1 settled task)") || !strings.Contains(text.String(), "Comparison unknown") {
		t.Fatalf("incomplete baseline = %+v, text = %s", report.QualityChange.Baseline, text.String())
	}
}

func qualityProposal(now time.Time) Message {
	proposal := requestMessage("proposal", "question", "quality-proposal", "alice", []string{"user"}, "s1", now.Add(-48*time.Hour))
	proposal.Subject = "Question: Apply one coder-template edit for example/large X1"
	proposal.Labels = []string{qualityProposalLabel}
	return proposal
}

func TestModelGateSelectionAndHoldReasons(t *testing.T) {
	report := *modelsFixture(t).Models
	report.Models[0].ConfirmedN = &report.Models[0].Tasks.Delivered
	report.Models[0].Tagged[0].Count = 30
	report.Models[0].Tagged[1].Count = 30
	now := report.Window.Until
	got, err := requestSnapshot().ModelGate(report, "tuner", now)
	if err != nil || !got.Due || got.Model != "example/large" || got.Miss != "X1" {
		t.Fatalf("tuner gate = %+v, err = %v", got, err)
	}
	audit, err := requestSnapshot().ModelGate(report, "audit", now)
	if err != nil || !audit.Due {
		t.Fatalf("audit gate = %+v, err = %v", audit, err)
	}
	report.Window.Covered = false
	got, err = requestSnapshot().ModelGate(report, "tuner", now)
	if err != nil || got.Due || got.Reason != "history_incomplete" {
		t.Fatalf("incomplete gate = %+v, err = %v", got, err)
	}
	report.Window.Covered = true

	change := qualityChangeAtWindow(qualityChangeMessage("change", report.Window.Since), report.Window)
	got, err = requestSnapshot(change).ModelGate(report, "tuner", now)
	if err != nil || got.Due || got.Reason != "open_quality_change" {
		t.Fatalf("open-change gate = %+v, err = %v", got, err)
	}
	got, err = requestSnapshot(qualityProposal(now)).ModelGate(report, "tuner", now)
	if err != nil || got.Due || got.Reason != "open_quality_proposal" {
		t.Fatalf("open-proposal gate = %+v, err = %v", got, err)
	}
}

func TestModelGateHonorsRecentLeaveUnchanged(t *testing.T) {
	report := *modelsFixture(t).Models
	report.Models[0].ConfirmedN = &report.Models[0].Tasks.Delivered
	report.Models[0].Tagged[0].Count = 30
	now := report.Window.Until
	proposal := qualityProposal(now)
	answer := requestMessage("unchanged", "answer", proposal.Thread, "user", []string{"alice"}, "s1", now.Add(-24*time.Hour), proposal.ID)
	answer.Body = "Leave unchanged"
	got, err := requestSnapshot(proposal, answer).ModelGate(report, "tuner", now)
	if err != nil || got.Due || got.Miss == "X1" {
		t.Fatalf("recent unchanged gate = %+v, err = %v", got, err)
	}
	report.Models[0].Tagged[1].Count = 30
	got, err = requestSnapshot(proposal, answer).ModelGate(report, "tuner", now)
	if err != nil || !got.Due || got.Miss != "X6" {
		t.Fatalf("other-miss gate = %+v, err = %v", got, err)
	}

	answer.Created = now.Add(-15 * 24 * time.Hour).Format(time.RFC3339Nano)
	proposal.Created = now.Add(-16 * 24 * time.Hour).Format(time.RFC3339Nano)
	got, err = requestSnapshot(proposal, answer).ModelGate(report, "tuner", now)
	if err != nil || !got.Due || got.Miss != "X1" {
		t.Fatalf("expired unchanged gate = %+v, err = %v", got, err)
	}
}
