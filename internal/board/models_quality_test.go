package board

import (
	"fmt"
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

func TestAttachQualityChangeUsesFrozenModelsWindow(t *testing.T) {
	model := modelsFixture(t)
	report := *model.Models
	change := qualityChangeAtWindow(qualityChangeMessage("change", report.Window.Since), report.Window)
	state := requestSnapshot(change)
	if err := state.AttachQualityChange(&report, report.Window.Until); err != nil {
		t.Fatal(err)
	}
	got := report.QualityChange
	if got == nil || got.Current.Verified || got.Current.Rate != nil || got.Current.N != 24 || got.TasksSinceStart != 24 || got.ReviewDue {
		t.Fatalf("quality evaluation = %+v", got)
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Quality change: example/large X1 · 75% (n=40) -> unknown (n=24)", "verified false", "in progress (24 of 30, ends 16 Dec 2026 21:00 UTC)"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("Models text lacks %q:\n%s", want, text.String())
		}
	}
	report.Models[0].Tasks.AwaitingReview = 4
	if err := state.AttachQualityChange(&report, report.Window.Until); err != nil {
		t.Fatal(err)
	}
	if got := report.QualityChange; got == nil || got.Current.N != 20 || got.Current.Rate == nil || *got.Current.Rate != 7.0/20.0 {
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
	if got == nil || !got.Current.Verified || got.Current.Rate == nil || *got.Current.Rate != 1 || got.Current.N != 1 || got.TasksSinceStart != 2 {
		t.Fatalf("quality evaluation = %+v", got)
	}
}

func TestAttachQualityChangeStopsAtThirtiethDelivery(t *testing.T) {
	state, started := modelHistoryFixture(t)
	for i := 1; i <= 31; i++ {
		task := fmt.Sprintf("t-%02d", i)
		modelHistoryEvent(t, &state, started, fmt.Sprintf("d-%02d", i), "alpha", "alpha-1", "handoff", 4*i,
			modelHistoryDelivery(task, strings.Repeat("a", 40), "S"), "task:"+task)
		if i < 30 {
			modelHistoryEvent(t, &state, started, fmt.Sprintf("r-%02d", i), "alpha", "alpha-lead", "review_response", 4*i+5,
				modelHistoryReview(task, "fix", 1, false, modelHistoryTag("X1", "high", true)), "task:"+task)
		}
	}
	change := qualityChangeMessage("change", started)
	change.Context["model"] = "model-a"
	state.Messages[change.Key] = change
	cutoff := started.Add(2 * time.Hour)
	report := ModelsReport{}
	if err := state.AttachQualityChange(&report, cutoff.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := report.QualityChange
	if got == nil || got.Current.Verified || got.Current.Rate != nil || got.Current.N != 30 || got.TasksSinceStart != 30 || !got.ReviewDue || got.pendingReviews != 1 || !got.Current.Until.Equal(cutoff) {
		t.Fatalf("waiting quality evaluation = %+v", got)
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "in progress (waiting for 1 reviews)") {
		t.Fatalf("waiting text = %s", text.String())
	}
	if err := state.AttachQualityChange(&report, cutoff.Add(qualityChangeReviewGrace)); err != nil {
		t.Fatal(err)
	}
	text.Reset()
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	if report.QualityChange.Current.Rate != nil || !report.QualityChange.reviewsExpired || !strings.Contains(text.String(), "unknown (1 tasks never reviewed)") {
		t.Fatalf("expired quality evaluation = %+v, text = %s", report.QualityChange, text.String())
	}
	modelHistoryEvent(t, &state, started, "r-30", "alpha", "alpha-lead", "review_response", 125,
		modelHistoryReview("t-30", "fix", 1, false, modelHistoryTag("X1", "high", true)), "task:t-30")
	report = ModelsReport{}
	if err := state.AttachQualityChange(&report, cutoff.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got = report.QualityChange
	if got == nil || !got.Current.Verified || got.Current.Rate == nil || *got.Current.Rate != 1 || got.Current.N != 30 || got.TasksSinceStart != 31 || !got.ReviewDue || !got.Current.Until.Equal(cutoff) {
		t.Fatalf("completed quality evaluation = %+v", got)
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
