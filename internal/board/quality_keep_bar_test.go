package board

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func qualityKeepBarJSON(t *testing.T, value any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func qualityKeepBarContext(maxRate float64, sufficient bool) map[string]any {
	return map[string]any{
		"history_weeks":      4.0,
		"swing_multiplier":   2.0,
		"weekly_swing":       (0.2 - maxRate) / 2,
		"required_reduction": 0.2 - maxRate,
		"history_sufficient": sufficient,
	}
}

func TestQualityKeepBarRecordedAtWindowOpen(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	change := qualityBarChangeMessage("change", started)
	change.Context["proposal_id"] = "proposal"
	change.Context["keep_bar"] = qualityKeepBarContext(0.1, true)
	parsed, err := requestSnapshot(change).OpenQualityChange()
	if err != nil {
		t.Fatal(err)
	}
	wire := qualityKeepBarJSON(t, parsed)
	if wire["proposal_id"] != "proposal" {
		t.Fatalf("proposal ID = %v", wire["proposal_id"])
	}
	bar, ok := wire["keep_bar"].(map[string]any)
	if !ok || bar["history_weeks"] != 4.0 || bar["swing_multiplier"] != 2.0 || bar["required_reduction"] != 0.1 || bar["history_sufficient"] != true {
		t.Fatalf("recorded keep bar = %#v", wire["keep_bar"])
	}
}

func TestQualityKeepBarChangedAfterWindowOpen(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	proposal := qualityProposal(started)
	proposal.Context = map[string]any{"event": "quality-proposal", "keep_bar": qualityKeepBarContext(0.1, true)}
	change := qualityBarChangeMessage("change", started)
	change.Context["proposal_id"] = proposal.ID
	change.Context["keep_bar"] = qualityKeepBarContext(0.2, true)
	report := ModelsReport{}
	if err := qualityApprovedSnapshot(proposal, change).AttachQualityChange(&report, started); err != nil {
		t.Fatal(err)
	}
	if got := qualityKeepBarJSON(t, report.QualityChange)["verdict"]; got != "bar_changed" {
		t.Fatalf("changed-bar verdict = %v", got)
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "Verdict: bar_changed (proposal mismatch).") || strings.Contains(text.String(), "Verdict: keep.") {
		t.Fatalf("changed-bar text = %s", text.String())
	}
}

func TestQualityKeepBarVerdict(t *testing.T) {
	started := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name       string
		findings   int
		sufficient bool
		want       string
	}{
		{name: "keep over the gain bar", findings: 3, sufficient: true, want: "keep"},
		{name: "roll back under the gain bar", findings: 9, sufficient: true, want: "rolled_back"},
		{name: "equal rate with zero swing", findings: 6, sufficient: true, want: "rolled_back"},
		{name: "not enough history", findings: 3, sufficient: false, want: "not_enough_history"},
	} {
		t.Run(test.name, func(t *testing.T) {
			bar := qualityKeepBarContext(0.2, test.sufficient)
			proposal := qualityProposal(started)
			proposal.Context = map[string]any{"event": "quality-proposal", "keep_bar": bar}
			change := qualityBarChangeMessage("change", started)
			change.Context["proposal_id"] = proposal.ID
			change.Context["keep_bar"] = bar
			state := qualityApprovedSnapshot(proposal, change)
			parsed, err := state.OpenQualityChange()
			if err != nil {
				t.Fatal(err)
			}
			evaluation := parsed.Evaluate(QualityChangeMetrics{WindowTasks: 30, WindowFindings: test.findings, WindowComplete: true, TasksSinceStart: 30}, started.Add(modelReportWindow))
			state.completeQualityVerdict(&evaluation)
			if got := qualityKeepBarJSON(t, evaluation)["verdict"]; got != test.want {
				t.Fatalf("verdict = %v, want %s", got, test.want)
			}
			if test.want == "keep" {
				var text strings.Builder
				if err := WriteModelsText(&text, Model{Models: &ModelsReport{QualityChange: &evaluation}}); err != nil {
					t.Fatal(err)
				}
				for _, want := range []string{"Keep bar: miss rate at most 20.0%", "Verdict: keep."} {
					if !strings.Contains(text.String(), want) {
						t.Errorf("models text lacks %q:\n%s", want, text.String())
					}
				}
			}
		})
	}
}

func TestTunerGateRecordsWeeklySwingBar(t *testing.T) {
	state, created := modelHistoryFixture(t)
	now := created.Add(35*24*time.Hour + time.Hour)
	for week := 0; week < 5; week++ {
		tasks := 1
		if week == 4 {
			tasks = 30
		}
		for task := 0; task < tasks; task++ {
			id := fmt.Sprintf("w%d-t%d", week, task)
			at := int((time.Duration(week)*7*24*time.Hour + time.Hour + 30*time.Minute) / time.Minute)
			modelHistoryEvent(t, &state, created, "d-"+id, "alpha", "alpha-1", "handoff", at,
				modelHistoryDelivery(id, strings.Repeat("a", 40), "S"), "task:"+id)
			tags := []map[string]any{}
			if week == 2 || week == 3 {
				tags = append(tags, modelHistoryTag("X1", "high", true))
			}
			if week == 4 {
				tags = append(tags, modelHistoryTag("X1", "high", true), modelHistoryTag("X1", "med", false))
			}
			modelHistoryEvent(t, &state, created, "r-"+id, "alpha", "alpha-lead", "review_response", at+1,
				modelHistoryReview(id, "pass", 1, false, tags...), "task:"+id)
		}
	}
	history, err := state.ModelHistory(now.Add(-7*24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	result, err := state.ModelGate(history.Report, "tuner", now)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Due {
		t.Fatalf("tuner gate = %+v", result)
	}
	bar, ok := qualityKeepBarJSON(t, result)["keep_bar"].(map[string]any)
	if !ok || bar["history_sufficient"] != true {
		t.Fatalf("gate keep bar = %#v", bar)
	}
	// Complete weekly rates 0, 0, 1, 1 have consecutive changes 0, 1, 0.
	// The running fifth week has rate 2 and must not enter the swing.
	if math.Abs(bar["weekly_swing"].(float64)-1.0/3.0) > 1e-9 || math.Abs(bar["required_reduction"].(float64)-2.0/3.0) > 1e-9 {
		t.Fatalf("gate keep bar = %#v, want swing 1/3 and required reduction 2/3", bar)
	}
}

func TestTunerGateRecordsNotEnoughHistory(t *testing.T) {
	report := *modelsFixture(t).Models
	report.Models[0].ConfirmedN = &report.Models[0].Tasks.Delivered
	report.Models[0].Tagged[0].Count = 30
	result, err := requestSnapshot().ModelGate(report, "tuner", report.Window.Until)
	if err != nil {
		t.Fatal(err)
	}
	bar, ok := qualityKeepBarJSON(t, result)["keep_bar"].(map[string]any)
	if !ok || bar["history_sufficient"] != false {
		t.Fatalf("gate keep bar = %#v", bar)
	}
}
