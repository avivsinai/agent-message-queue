package board

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

var pureGateWindow = ModelsWindow{
	Since: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
	Until: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), Covered: true,
}

func TestGateTunerPureHoldsAndSelection(t *testing.T) {
	history := ModelHistory{Report: *modelsFixture(t).Models}
	history.Report.Window = pureGateWindow
	history.Report.Models[0].Tagged[0].Count = 30
	history.Report.Models[0].Tagged[1].Count = 30
	got := GateTuner(history, false, nil)
	if !got.Due || got.Model != "example/large" || got.Miss != "X1" || got.Count != 30 {
		t.Fatalf("tuner = %+v", got)
	}
	for _, test := range []struct {
		name, reason string
		change, hold bool
	}{
		{name: "open change", change: true, reason: "open_quality_change"},
		{name: "open proposal", hold: true, reason: "open_quality_proposal"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := GateTuner(history, test.change, func(_, _ string) bool { return test.hold })
			if got.Due || got.Reason != test.reason {
				t.Fatalf("held tuner = %+v", got)
			}
		})
	}
	got = GateTuner(history, false, func(model, miss string) bool { return model == "example/large" && miss == "X1" })
	if !got.Due || got.Miss != "X6" {
		t.Fatalf("one declined miss suppressed the other: %+v", got)
	}
	history.Report.Window.Covered = false
	got = GateTuner(history, false, nil)
	if got.Due || got.Reason != "history_incomplete" {
		t.Fatalf("incomplete tuner = %+v", got)
	}
}

func TestGateAuditPureWindowAndAuditedSample(t *testing.T) {
	tasks := pureAuditTasks(20)
	history := ModelHistory{Tasks: tasks}
	if got := GateAudit(history, pureGateWindow); !got.Due {
		t.Fatalf("20-task audit = %+v", got)
	}
	if got := GateAudit(ModelHistory{Tasks: tasks[:19]}, pureGateWindow); got.Due || got.Reason != "insufficient_tasks" {
		t.Fatalf("19-task audit = %+v", got)
	}
	for i := range tasks {
		tasks[i].Audited = true
	}
	if got := GateAudit(ModelHistory{Tasks: tasks}, pureGateWindow); got.Due || got.Reason != "window_audited" {
		t.Fatalf("audited window = %+v", got)
	}
	window := pureGateWindow
	window.Covered = false
	if got := GateAudit(history, window); got.Due || got.Reason != "history_incomplete" {
		t.Fatalf("incomplete audit = %+v", got)
	}
}

func TestSampleTasksDeterministicBalancedAndOrderFree(t *testing.T) {
	tasks := pureAuditTasks(30)
	first, err := SampleTasks(tasks, 24, pureGateWindow)
	if err != nil {
		t.Fatal(err)
	}
	reversed := slices.Clone(tasks)
	slices.Reverse(reversed)
	second, err := SampleTasks(reversed, 24, pureGateWindow)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(first, second) {
		t.Fatal("input order changed the sample")
	}
	seen := map[string]bool{}
	sizes := map[string]int{}
	fix := 0
	for _, task := range first {
		if seen[task.Task] {
			t.Fatalf("duplicate task %q", task.Task)
		}
		seen[task.Task] = true
		sizes[*task.Size]++
		if *task.FirstVerdict == "fix" {
			fix++
		}
	}
	if len(first) != 24 || fix != 4 {
		t.Fatalf("sample n=%d fix=%d, want 24 and 4", len(first), fix)
	}
	for _, size := range []string{"L", "M", "S"} {
		if sizes[size] != 8 {
			t.Errorf("size %s = %d, want 8", size, sizes[size])
		}
	}
}

func TestSampleTasksSkipsOnlyUnknownOrIneligibleEvidence(t *testing.T) {
	tasks := pureAuditTasks(20)
	escaped := true
	for i := range tasks {
		tasks[i].Escaped = &escaped
		tasks[i].Size = nil
	}
	tasks = append(tasks,
		ModelTask{Task: "unknown-verdict", FirstVerdict: stringPointerForQuality("takeover"), DeliveredAt: timePointerForQuality(pureGateWindow.Since)},
		ModelTask{Task: "nil-verdict", DeliveredAt: timePointerForQuality(pureGateWindow.Since)},
		ModelTask{Task: "outside-window", FirstVerdict: stringPointerForQuality("pass"), DeliveredAt: timePointerForQuality(pureGateWindow.Until)},
		tasks[0],
	)
	got, err := SampleTasks(tasks, 20, pureGateWindow)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, task := range got {
		if seen[task.Task] || task.Audited || task.FirstVerdict == nil || (*task.FirstVerdict != "pass" && *task.FirstVerdict != "fix") || task.DeliveredAt == nil {
			t.Fatalf("ineligible or duplicate task in sample: %+v", task)
		}
		seen[task.Task] = true
		if task.Escaped == nil || !*task.Escaped {
			t.Fatalf("escaped task was dropped: %+v", task)
		}
	}
	if len(got) != 20 {
		t.Fatalf("sampled %d tasks", len(got))
	}
}

func TestSampleTasksSkipsAuditedAndRefusesSmallSamples(t *testing.T) {
	tasks := pureAuditTasks(20)
	for i := range tasks {
		tasks[i].Audited = true
	}
	if _, err := SampleTasks(tasks, 20, pureGateWindow); !errors.Is(err, ErrModelSampleInsufficient) {
		t.Fatalf("fully audited sample error = %v", err)
	}
	if _, err := SampleTasks(tasks[:19], 20, pureGateWindow); !errors.Is(err, ErrModelSampleInsufficient) {
		t.Fatalf("small sample error = %v", err)
	}
	if _, err := SampleTasks(pureAuditTasks(20), 19, pureGateWindow); err == nil {
		t.Fatal("sample below the audit minimum was accepted")
	}
}

func pureAuditTasks(n int) []ModelTask {
	tasks := make([]ModelTask, 0, n)
	for i := range n {
		verdict := "pass"
		if i%5 == 4 {
			verdict = "fix"
		}
		size := []string{"L", "M", "S"}[i%3]
		at := pureGateWindow.Since.Add(time.Duration(i) * time.Minute)
		tasks = append(tasks, ModelTask{
			Task: fmt.Sprintf("task-%03d", i), Model: "example/large",
			Size: &size, FirstVerdict: &verdict, DeliveredAt: &at,
		})
	}
	return tasks
}

func stringPointerForQuality(value string) *string     { return &value }
func timePointerForQuality(value time.Time) *time.Time { return &value }
