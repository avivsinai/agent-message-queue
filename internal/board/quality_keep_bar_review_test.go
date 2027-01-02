package board

import (
	"strings"
	"testing"
	"time"
)

// Regression coverage for the independent fixed-bar review.
func qualityReviewEvaluation(t *testing.T, state Snapshot, change Message, findings int, now time.Time) QualityChangeEvaluation {
	t.Helper()
	parsed, err := state.OpenQualityChange()
	if err != nil {
		t.Fatal(err)
	}
	if parsed.MessageID != change.ID {
		t.Fatalf("open change = %s, want %s", parsed.MessageID, change.ID)
	}
	windowEnd := parsed.Started.Add(time.Duration(parsed.WindowSeconds) * time.Second)
	if now.Before(windowEnd) {
		now = windowEnd
	}
	evaluation := parsed.Evaluate(QualityChangeMetrics{WindowTasks: 30, WindowFindings: findings, WindowComplete: true, TasksSinceStart: 30}, now)
	state.completeQualityVerdict(&evaluation)
	return evaluation
}

func qualityReviewProposal(started time.Time, bar map[string]any) Message {
	proposal := qualityProposal(started)
	proposal.Context = map[string]any{"event": "quality-proposal", "keep_bar": bar}
	return proposal
}

func qualityBarChangeMessage(id string, started time.Time) Message {
	change := qualityChangeMessage(id, started)
	change.Context["baseline_since"] = started.Add(-modelReportWindow).Format(time.RFC3339Nano)
	change.Context["window_seconds"] = float64(modelReportWindow / time.Second)
	return change
}

func qualityApprovedSnapshot(proposal, change Message, extra ...Message) Snapshot {
	started, _ := time.Parse(time.RFC3339Nano, stringValue(change.Context["started"]))
	answer := requestMessage("approval-"+proposal.ID, "answer", proposal.Thread, "user", []string{proposal.From}, proposal.Session, started.Add(-time.Second), proposal.ID)
	answer.Body = "Apply edit"
	messages := append([]Message{proposal, answer, change}, extra...)
	return requestSnapshot(messages...)
}

func TestQualityKeepBarRequiresProposalID(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	change := qualityBarChangeMessage("change", started)
	change.Context["keep_bar"] = qualityKeepBarContext(0.2, true)
	evaluation := qualityReviewEvaluation(t, requestSnapshot(change), change, 5, started.Add(48*time.Hour))
	if evaluation.Verdict != "bar_changed" {
		t.Fatalf("missing-proposal verdict = %q", evaluation.Verdict)
	}
}

func TestQualityKeepBarRequiresFixedRule(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bar := qualityKeepBarContext(0.2, true)
	bar["history_weeks"] = 1.0
	bar["swing_multiplier"] = 0.0
	proposal := qualityReviewProposal(started, bar)
	change := qualityBarChangeMessage("change", started)
	change.Context["proposal_id"] = proposal.ID
	change.Context["keep_bar"] = bar
	evaluation := qualityReviewEvaluation(t, qualityApprovedSnapshot(proposal, change), change, 5, started.Add(48*time.Hour))
	if evaluation.Verdict != "bar_changed" {
		t.Fatalf("non-fixed-rule verdict = %q", evaluation.Verdict)
	}
}

func TestQualityKeepBarWindowPredatesMeasurement(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name            string
		proposalCreated time.Time
		todoCreated     time.Time
	}{
		{name: "window chosen after todo creation", proposalCreated: started.Add(-time.Hour), todoCreated: started.Add(10 * 24 * time.Hour)},
		{name: "window starts before proposal", proposalCreated: started.Add(time.Hour), todoCreated: started.Add(2 * time.Hour)},
	} {
		t.Run(test.name, func(t *testing.T) {
			bar := qualityKeepBarContext(0.2, true)
			proposal := qualityReviewProposal(started, bar)
			proposal.Created = test.proposalCreated.Format(time.RFC3339Nano)
			change := qualityBarChangeMessage("change", started)
			change.Context["proposal_id"] = proposal.ID
			change.Context["keep_bar"] = bar
			change.Created = test.todoCreated.Format(time.RFC3339Nano)
			evaluation := qualityReviewEvaluation(t, qualityApprovedSnapshot(proposal, change), change, 5, test.todoCreated.Add(48*time.Hour))
			if evaluation.Verdict != "bar_changed" {
				t.Fatalf("post-measurement-window verdict = %q", evaluation.Verdict)
			}
		})
	}
}

func TestQualityKeepBarRejectsSecondTodoForProposal(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bar := qualityKeepBarContext(0.2, true)
	proposal := qualityReviewProposal(started, bar)
	first := qualityBarChangeMessage("first", started)
	first.Context["proposal_id"] = proposal.ID
	first.Context["keep_bar"] = bar
	closer := requestMessage("result", "status", "quality", "bob", []string{"alice"}, "s1", started.Add(time.Hour), first.ID)
	closer.Labels = []string{"done"}
	secondStarted := started.Add(2 * time.Hour)
	second := qualityBarChangeMessage("second", secondStarted)
	second.Context["proposal_id"] = proposal.ID
	second.Context["keep_bar"] = bar
	state := qualityApprovedSnapshot(proposal, second, first, closer)
	evaluation := qualityReviewEvaluation(t, state, second, 5, secondStarted.Add(48*time.Hour))
	if evaluation.Verdict != "bar_changed" {
		t.Fatalf("second-todo verdict = %q", evaluation.Verdict)
	}
}

func TestQualityKeepBarReportsPrunedProposal(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bar := qualityKeepBarContext(0.2, true)
	change := qualityBarChangeMessage("change", started)
	change.Context["proposal_id"] = "proposal"
	change.Context["keep_bar"] = bar
	state := requestSnapshot(change)
	state.PrunedIDs = map[string]time.Time{"proposal": started.Add(-time.Hour)}
	evaluation := qualityReviewEvaluation(t, state, change, 5, started.Add(48*time.Hour))
	if evaluation.Verdict != "proposal_pruned" {
		t.Fatalf("pruned-proposal verdict = %q", evaluation.Verdict)
	}
}

func TestQualityChangeWithoutBarKeepsLegacyVerdict(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	change := qualityChangeMessage("change", started)
	parsed, err := requestSnapshot(change).OpenQualityChange()
	if err != nil {
		t.Fatal(err)
	}
	evaluation := parsed.Evaluate(QualityChangeMetrics{WindowTasks: 30, WindowFindings: 5, WindowComplete: true, TasksSinceStart: 30}, started.Add(48*time.Hour))
	wire := qualityKeepBarJSON(t, evaluation)
	if evaluation.Verdict != "" || wire["max_miss_rate"] != nil {
		t.Fatalf("legacy evaluation = %#v", wire)
	}
	baseline := 0.2
	evaluation.Baseline.Rate = &baseline
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &ModelsReport{QualityChange: &evaluation}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "Keep or roll back now.") {
		t.Fatalf("legacy text = %s", text.String())
	}
}

func TestQualityKeepBarMatchingProposalCanKeep(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bar := qualityKeepBarContext(0.2, true)
	proposal := qualityReviewProposal(started, bar)
	change := qualityBarChangeMessage("change", started)
	change.Context["proposal_id"] = proposal.ID
	change.Context["keep_bar"] = bar
	evaluation := qualityReviewEvaluation(t, qualityApprovedSnapshot(proposal, change), change, 5, started.Add(48*time.Hour))
	if evaluation.Verdict != "keep" {
		t.Fatalf("matching-proposal evaluation = %#v", qualityKeepBarJSON(t, evaluation))
	}
}

func TestQualityKeepBarLimitHasTolerance(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bar := qualityKeepBarContext(0.2, true)
	bar["weekly_swing"] = 0.05
	bar["required_reduction"] = 0.1
	proposal := qualityReviewProposal(started, bar)
	change := qualityBarChangeMessage("change", started)
	change.Context["proposal_id"] = proposal.ID
	change.Context["keep_bar"] = bar
	change.Context["baseline_rate"] = 0.3
	evaluation := qualityReviewEvaluation(t, qualityApprovedSnapshot(proposal, change), change, 6, started.Add(48*time.Hour))
	if evaluation.Verdict != "keep" {
		t.Fatalf("floating-limit verdict = %q, max = %v", evaluation.Verdict, evaluation.MaxMissRate)
	}
}

func TestQualityKeepBarRequiresMatchingProposalIdentity(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct{ name, model, miss string }{
		{name: "different model", model: "other/small", miss: "X1"},
		{name: "different miss", model: "example/large", miss: "X5"},
	} {
		t.Run(test.name, func(t *testing.T) {
			bar := qualityKeepBarContext(0.2, true)
			proposal := qualityReviewProposal(started, bar)
			change := qualityBarChangeMessage("change", started)
			change.Context["proposal_id"] = proposal.ID
			change.Context["keep_bar"] = bar
			change.Context["model"] = test.model
			change.Context["miss"] = test.miss
			evaluation := qualityReviewEvaluation(t, qualityApprovedSnapshot(proposal, change), change, 5, started.Add(48*time.Hour))
			if evaluation.Verdict != "bar_changed" {
				t.Fatalf("different-proposal verdict = %q", evaluation.Verdict)
			}
		})
	}
}

func TestQualityKeepBarUsesMeasuredBaseline(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name     string
		recorded float64
		measured float64
		n        int
		findings int
		want     string
	}{
		{name: "recorded baseline bypass", recorded: 0.9, measured: 0.2, n: 1, findings: 15, want: "rolled_back"},
		{name: "late honest baseline reviews", recorded: 0.25, measured: 12.0 / 42.0, n: 40, findings: 0, want: "keep"},
	} {
		t.Run(test.name, func(t *testing.T) {
			bar := qualityKeepBarContext(0.2, true)
			bar["weekly_swing"] = 0.05
			bar["required_reduction"] = 0.1
			proposal := qualityReviewProposal(started, bar)
			change := qualityBarChangeMessage("change", started)
			change.Context["proposal_id"] = proposal.ID
			change.Context["keep_bar"] = bar
			change.Context["baseline_rate"] = test.recorded
			change.Context["baseline_n"] = float64(test.n)
			state := qualityApprovedSnapshot(proposal, change)
			parsed, err := state.OpenQualityChange()
			if err != nil {
				t.Fatal(err)
			}
			evaluation := parsed.Evaluate(QualityChangeMetrics{WindowTasks: 30, WindowFindings: test.findings, WindowComplete: true, TasksSinceStart: 30}, started.Add(modelReportWindow))
			measured := test.measured
			evaluation.Baseline = QualityMeasurement{Rate: &measured, Verified: true, Until: started}
			evaluation.baselineSet = true
			state.completeQualityVerdict(&evaluation)
			if evaluation.Verdict != test.want {
				t.Fatalf("measured-baseline verdict = %q, want %s", evaluation.Verdict, test.want)
			}
		})
	}
}

func TestQualityKeepBarUnknownMeasurementBecomesFinal(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bar := qualityKeepBarContext(0.2, true)
	proposal := qualityReviewProposal(started, bar)
	change := qualityBarChangeMessage("change", started)
	change.Context["proposal_id"] = proposal.ID
	change.Context["keep_bar"] = bar
	state := qualityApprovedSnapshot(proposal, change)
	parsed, err := state.OpenQualityChange()
	if err != nil {
		t.Fatal(err)
	}
	evaluation := parsed.Evaluate(QualityChangeMetrics{WindowComplete: true}, started.Add(90*24*time.Hour))
	state.completeQualityVerdict(&evaluation)
	if evaluation.Verdict != "not_enough_history" {
		t.Fatalf("final-unknown verdict = %q", evaluation.Verdict)
	}
}

func TestQualityKeepBarWindowTimingBoundaries(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name           string
		proposalOffset time.Duration
		todoOffset     time.Duration
		startOffset    time.Duration
	}{
		{name: "start must follow proposal", proposalOffset: 30 * time.Second, todoOffset: 45 * time.Second},
		{name: "start must not follow todo", proposalOffset: -48 * time.Hour, startOffset: time.Hour},
	} {
		t.Run(test.name, func(t *testing.T) {
			windowStart := base.Add(test.startOffset)
			bar := qualityKeepBarContext(0.2, true)
			proposal := qualityReviewProposal(windowStart, bar)
			proposal.Created = base.Add(test.proposalOffset).Format(time.RFC3339Nano)
			change := qualityBarChangeMessage("change", windowStart)
			change.Context["proposal_id"] = proposal.ID
			change.Context["keep_bar"] = bar
			change.Created = base.Add(test.todoOffset).Format(time.RFC3339Nano)
			evaluation := qualityReviewEvaluation(t, qualityApprovedSnapshot(proposal, change), change, 5, windowStart.Add(48*time.Hour))
			if evaluation.Verdict != "bar_changed" {
				t.Fatalf("timing verdict = %q", evaluation.Verdict)
			}
		})
	}
}

func TestQualityKeepBarRequiresApproval(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name, answer string
		from         string
		late         bool
	}{
		{name: "missing answer"},
		{name: "declined edit", answer: "Leave unchanged"},
		{name: "late approval", answer: "Apply edit", late: true},
		// Review finding: an agent must not approve its own template edit with an Apply edit answer.
		{name: "lead approval", answer: "Apply edit", from: "lead"},
	} {
		t.Run(test.name, func(t *testing.T) {
			bar := qualityKeepBarContext(0.2, true)
			proposal := qualityReviewProposal(started, bar)
			change := qualityBarChangeMessage("change", started)
			change.Context["proposal_id"] = proposal.ID
			change.Context["keep_bar"] = bar
			messages := []Message{proposal, change}
			if test.answer != "" {
				created := started.Add(-time.Second)
				if test.late {
					created = started.Add(time.Second)
				}
				from := test.from
				if from == "" {
					from = "user"
				}
				answer := requestMessage("answer", "answer", proposal.Thread, from, []string{proposal.From}, proposal.Session, created, proposal.ID)
				answer.Body = test.answer
				messages = append(messages, answer)
			}
			evaluation := qualityReviewEvaluation(t, requestSnapshot(messages...), change, 5, started.Add(48*time.Hour))
			wire := qualityKeepBarJSON(t, evaluation)
			if evaluation.Verdict != "bar_changed" || wire["bar_change_cause"] != "answer" {
				t.Fatalf("approval evaluation = %#v", wire)
			}
		})
	}
}

func TestQualityKeepBarRequiresSevenDayWindow(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bar := qualityKeepBarContext(0.2, true)
	proposal := qualityReviewProposal(started, bar)
	change := qualityBarChangeMessage("change", started)
	change.Context["proposal_id"] = proposal.ID
	change.Context["keep_bar"] = bar
	change.Context["baseline_since"] = started.Add(-time.Hour).Format(time.RFC3339Nano)
	change.Context["window_seconds"] = 3600.0
	evaluation := qualityReviewEvaluation(t, qualityApprovedSnapshot(proposal, change), change, 5, started.Add(time.Hour))
	wire := qualityKeepBarJSON(t, evaluation)
	if evaluation.Verdict != "bar_changed" || wire["bar_change_cause"] != "window" {
		t.Fatalf("short-window evaluation = %#v", wire)
	}
}

func TestQualityKeepBarUnknownBaselineDelay(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bar := qualityKeepBarContext(0.2, true)
	proposal := qualityReviewProposal(started, bar)
	change := qualityBarChangeMessage("change", started)
	change.Context["proposal_id"] = proposal.ID
	change.Context["keep_bar"] = bar
	state := qualityApprovedSnapshot(proposal, change)
	parsed, err := state.OpenQualityChange()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		now  time.Time
		want string
	}{
		{name: "pending during review delay", now: started.Add(48 * time.Hour), want: "pending"},
		{name: "final after review delay", now: started.Add(90 * 24 * time.Hour), want: "not_enough_history"},
	} {
		t.Run(test.name, func(t *testing.T) {
			evaluation := parsed.Evaluate(QualityChangeMetrics{WindowTasks: 30, WindowFindings: 5, WindowComplete: true, TasksSinceStart: 30}, test.now)
			rate := 1.0 / 6.0
			evaluation.Current.Rate = &rate
			evaluation.Current.Verified = true
			evaluation.Baseline = QualityMeasurement{Until: started}
			evaluation.baselineSet = true
			state.completeQualityVerdict(&evaluation)
			if evaluation.Verdict != test.want {
				t.Fatalf("unknown-baseline verdict = %q, want %s", evaluation.Verdict, test.want)
			}
		})
	}
}
