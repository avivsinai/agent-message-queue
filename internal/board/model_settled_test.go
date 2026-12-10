package board

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// t-models-settled: unsettled work must not change the settled cohort's rate
// or findings, and later review rounds must not disappear at the report boundary.
func TestModelHistoryUsesOnlySettledTasksForCohortMetrics(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "settled-delivery", "alpha", "alpha-1", "handoff", 0,
		modelHistoryDelivery("settled-task", strings.Repeat("a", 40), "S"), "task:settled-task")
	modelHistoryEvent(t, &state, created, "pending-delivery", "alpha", "alpha-1", "handoff", 5,
		modelHistoryDelivery("unsettled-task", strings.Repeat("b", 40), "S"), "task:unsettled-task")
	modelHistoryEvent(t, &state, created, "pending-first", "alpha", "alpha-lead", "review_response", 10,
		modelHistoryReview("unsettled-task", "fix", 1, false, modelHistoryTag("X1", "high", true)))
	modelHistoryEvent(t, &state, created, "settled-first", "alpha", "alpha-lead", "review_response", 12,
		modelHistoryReview("settled-task", "pass", 1, false))
	modelHistoryEvent(t, &state, created, "settled-second", "alpha", "alpha-lead", "review_response", 20,
		modelHistoryReview("settled-task", "fix", 2, false, modelHistoryTag("X1", "high", true)))
	modelHistoryEvent(t, &state, created, "settled-final", "alpha", "alpha-lead", "review_response", 40,
		modelHistoryReview("settled-task", "pass", 3, false, modelHistoryTag("X2", "low", true)))

	history, err := state.ModelHistory(created, created.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Report.Models) != 1 || len(history.Findings) != 3 {
		t.Fatalf("cohort report = %+v, findings = %+v", history.Report.Models, history.Findings)
	}
	row := history.Report.Models[0]
	if row.Tasks.Delivered != 2 || row.Tasks.AwaitingReview != 1 || row.Tasks.PassFirst != 1 ||
		row.Rates.FirstPass == nil || *row.Rates.FirstPass != 1 ||
		row.Rates.ReworkRoundsMean == nil || *row.Rates.ReworkRoundsMean != 3 {
		t.Fatalf("settled cohort metrics = %+v, rates = %+v", row.Tasks, row.Rates)
	}
	seen := map[string]int{}
	for _, miss := range row.Tagged {
		seen[miss.Miss] = miss.Count
	}
	if seen["X1"] != 1 || seen["X2"] != 1 {
		t.Fatalf("settled findings = %+v, want no finding from the unsettled task", row.Tagged)
	}
	data, err := json.Marshal(row.Tasks)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"awaiting_review":1`) {
		t.Fatalf("awaiting_review is absent from the public count: %s", data)
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &history.Report}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "First pass: 100% (n=2 (1 awaiting review) · 1 passed first)") {
		t.Fatalf("waiting-task denominator is missing: %s", text.String())
	}
}

// t-models-settled: the audit gate and sample must use the same settled set.
func TestModelAuditGateUsesSettledReportCounts(t *testing.T) {
	report := *modelsFixture(t).Models
	report.Models[0].Tasks.AwaitingReview = 5
	report.Models[1].Tasks.AwaitingReview = 3
	got, err := requestSnapshot().ModelGate(report, "audit", report.Window.Until)
	if err != nil || got.Due || got.Reason != "insufficient_tasks" {
		t.Fatalf("audit gate counted unsettled tasks: %+v, err = %v", got, err)
	}
}

// t-models-settled: late settlements and audit marks must not move a closed sample.
func TestModelAuditSampleFreezesAtWindowEnd(t *testing.T) {
	tasks := pureAuditTasks(28)
	initial, err := SampleTasks(tasks, 20, pureGateWindow, "")
	if err != nil {
		t.Fatal(err)
	}
	sampled := map[string]bool{}
	for _, task := range initial {
		sampled[task.Task] = true
	}
	late, audited := map[string]bool{}, map[string]bool{}
	for _, task := range initial[:7] {
		late[task.Task], audited[task.Task] = true, true
	}
	for _, task := range tasks {
		if len(late) == 8 {
			break
		}
		if !sampled[task.Task] {
			late[task.Task] = true
		}
	}
	for i := range tasks {
		if !late[tasks[i].Task] {
			continue
		}
		settledAt := pureGateWindow.Until.Add(time.Minute)
		tasks[i].SettledAt = &settledAt
		tasks[i].Audited = audited[tasks[i].Task]
	}
	if got := len(SettledModelTasks(tasks, pureGateWindow)); got != 28 {
		t.Fatalf("settled helper dropped late settlements: got %d, want 28", got)
	}
	after, err := SampleTasks(tasks, 20, pureGateWindow, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range after {
		if late[task.Task] {
			t.Errorf("late settlement remained in the closed sample: %s", task.Task)
		}
		if task.Audited {
			t.Errorf("audited task was not pushed out of the closed sample: %s", task.Task)
		}
	}
}

func TestModelAuditUsesTheSettledCohort(t *testing.T) {
	for _, test := range []struct {
		name     string
		verdicts []*string
		want     bool
	}{
		{name: "pass and takeover", verdicts: []*string{modelStringPointer("pass"), modelStringPointer("takeover")}, want: true},
		{name: "unreviewed", verdicts: []*string{nil}},
		{name: "last fix is unsettled", verdicts: []*string{modelStringPointer("fix")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tasks := pureAuditTasks(20)
			for i := range tasks {
				tasks[i].FinalVerdict = test.verdicts[i%len(test.verdicts)]
			}
			for _, mode := range []struct {
				name    string
				samples func() ([]ModelTask, error)
			}{
				{name: "raw sample", samples: func() ([]ModelTask, error) {
					return SampleTasks(tasks, 20, pureGateWindow, "")
				}},
				{name: "settled helper sample", samples: func() ([]ModelTask, error) {
					return SampleTasks(SettledModelTasks(tasks, pureGateWindow), 20, pureGateWindow, "")
				}},
			} {
				_, err := mode.samples()
				if test.want && err != nil {
					t.Fatalf("%s: %v", mode.name, err)
				}
				if !test.want && !errors.Is(err, ErrModelSampleInsufficient) {
					t.Fatalf("%s: unsettled tasks entered sample: %v", mode.name, err)
				}
			}
			got := GateAudit(ModelHistory{Tasks: tasks}, pureGateWindow, "")
			if test.want && !got.Due {
				t.Fatalf("settled audit not due: %+v", got)
			}
			if !test.want && (got.Due || got.Reason != "insufficient_tasks") {
				t.Fatalf("unsettled audit opened the gate: %+v", got)
			}
		})
	}
}
