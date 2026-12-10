package board

import (
	"bytes"
	"encoding/json"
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
	for i := range history.Report.Models {
		history.Report.Models[i].ConfirmedN = intPointerForQuality(history.Report.Models[i].Tasks.Delivered)
	}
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

func TestGateTunerSumsModelAcrossTeams(t *testing.T) {
	history := ModelHistory{Report: ModelsReport{Window: pureGateWindow, Models: []ModelQuality{
		{Model: "example/large", Team: "alpha", Size: "all", ConfirmedN: intPointerForQuality(30), Tagged: []ModelMiss{{Miss: "X1", Count: 20}}},
		{Model: "example/large", Team: "beta", Size: "all", ConfirmedN: intPointerForQuality(30), Tagged: []ModelMiss{{Miss: "X1", Count: 15}}},
		{Model: "example/large", Team: "alpha", Size: "M", ConfirmedN: intPointerForQuality(30), Tagged: []ModelMiss{{Miss: "X1", Count: 50}}},
	}}}
	got := GateTuner(history, false, nil)
	if !got.Due || got.Count != 35 || got.Team != "" {
		t.Fatalf("cross-team tuner = %+v", got)
	}
}

func TestGateTunerExcludesUnattributedModelFindings(t *testing.T) {
	history := ModelHistory{Report: ModelsReport{Window: pureGateWindow, Models: []ModelQuality{
		{Model: "example/unknown", Size: "all", Tagged: []ModelMiss{{Miss: "X1", Count: 60}}},
		{Model: "example/declared", Size: "all", DeclaredUnconfirmedN: intPointerForQuality(30), Tagged: []ModelMiss{{Miss: "X1", Count: 30}}},
	}}}
	if got := GateTuner(history, false, nil); !got.Due || got.Model != "example/declared" || got.Count != 30 {
		t.Fatalf("unattributed findings entered tuner: %+v", got)
	}
}

func TestGateAuditPureWindowAndAuditedSample(t *testing.T) {
	tasks := pureAuditTasks(20)
	history := ModelHistory{Tasks: tasks}
	if got := GateAudit(history, pureGateWindow, ""); !got.Due {
		t.Fatalf("20-task audit = %+v", got)
	}
	if got := GateAudit(ModelHistory{Tasks: tasks[:19]}, pureGateWindow, ""); got.Due || got.Reason != "insufficient_tasks" {
		t.Fatalf("19-task audit = %+v", got)
	}
	for i := range tasks {
		tasks[i].Audited = true
	}
	if got := GateAudit(ModelHistory{Tasks: tasks}, pureGateWindow, ""); got.Due || got.Reason != "window_audited" {
		t.Fatalf("audited window = %+v", got)
	}
	window := pureGateWindow
	window.Covered = false
	if got := GateAudit(history, window, ""); got.Due || got.Reason != "history_incomplete" {
		t.Fatalf("incomplete audit = %+v", got)
	}
}

func TestGateAuditFixedSampleWithProgressAndMetadataChanges(t *testing.T) {
	tasks := pureAuditTasks(40)
	initial, err := SampleTasks(tasks, 20, pureGateWindow, "")
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := auditTaskIDs(initial)
	for i, task := range initial {
		for j := range tasks {
			if tasks[j].Task == task.Task {
				tasks[j].Audited = i < 12
				tasks[j].Rounds++
				tasks[j].RepoLabel = "reviewed-again"
			}
		}
	}
	resumed, err := SampleTasks(tasks, 20, pureGateWindow, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wantIDs, auditTaskIDs(resumed)) {
		t.Fatal("audited replacements or metadata changed the fixed sample")
	}
	for i, task := range resumed {
		if task.Audited != (i < 12) {
			t.Fatalf("audit flag at sample row %d = %v", i, task.Audited)
		}
	}
	if got := GateAudit(ModelHistory{Tasks: tasks}, pureGateWindow, ""); !got.Due {
		t.Fatalf("12 audited rows closed the window early: %+v", got)
	}
	for i := range tasks {
		for _, task := range resumed {
			if tasks[i].Task == task.Task {
				tasks[i].Audited = true
			}
		}
	}
	if got := GateAudit(ModelHistory{Tasks: tasks}, pureGateWindow, ""); got.Due || got.Reason != "window_audited" {
		t.Fatalf("finished sample reopened: %+v", got)
	}
}

func TestSampleTasksDeterministicBalancedAndOrderFree(t *testing.T) {
	tasks := pureAuditTasks(30)
	first, err := SampleTasks(tasks, 24, pureGateWindow, "")
	if err != nil {
		t.Fatal(err)
	}
	reversed := slices.Clone(tasks)
	slices.Reverse(reversed)
	second, err := SampleTasks(reversed, 24, pureGateWindow, "")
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

func TestSampleTasksIncludesTakeoverInFixBucket(t *testing.T) {
	tasks := pureAuditTasks(20)
	for i := range tasks {
		if *tasks[i].FirstVerdict == "fix" {
			tasks[i].FirstVerdict = stringPointerForQuality("takeover")
			tasks[i].FinalVerdict = stringPointerForQuality("pass")
		}
	}
	got, err := SampleTasks(tasks, 20, pureGateWindow, "")
	if err != nil {
		t.Fatal(err)
	}
	takeover := 0
	for _, task := range got {
		if *task.FirstVerdict == "takeover" {
			takeover++
		}
	}
	if takeover != 4 {
		t.Fatalf("takeover rows = %d, want the 20%% bucket", takeover)
	}
}

func TestSampleTasksSkipsUnknownEvidence(t *testing.T) {
	tasks := pureAuditTasks(20)
	escaped := true
	for i := range tasks {
		tasks[i].Escaped = &escaped
		tasks[i].Size = nil
	}
	tasks = append(tasks,
		ModelTask{Task: "nil-verdict", DeliveredAt: timePointerForQuality(pureGateWindow.Since)},
		ModelTask{Task: "before-window", FirstVerdict: stringPointerForQuality("pass"), DeliveredAt: timePointerForQuality(pureGateWindow.Since.Add(-time.Second))},
		ModelTask{Task: "at-window-end", FirstVerdict: stringPointerForQuality("pass"), DeliveredAt: timePointerForQuality(pureGateWindow.Until)},
		ModelTask{Task: "nil-time", FirstVerdict: stringPointerForQuality("pass")},
		tasks[0],
	)
	got, err := SampleTasks(tasks, 30, pureGateWindow, "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, task := range got {
		if seen[task.Task] || task.FirstVerdict == nil || (*task.FirstVerdict != "pass" && *task.FirstVerdict != "fix") || task.DeliveredAt == nil {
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

func TestSampleTasksDedupesByCanonicalRow(t *testing.T) {
	tasks := pureAuditTasks(20)
	changed := tasks[0]
	changed.Rounds = 99
	changedAgain := tasks[0]
	changedAgain.Rounds = 50
	first := append(slices.Clone(tasks), changed, changedAgain)
	second := slices.Clone(first)
	slices.Reverse(second)
	got, err := SampleTasks(first, 20, pureGateWindow, "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := SampleTasks(second, 20, pureGateWindow, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, other) {
		t.Fatal("duplicate input order changed the sample")
	}
	candidates := []ModelTask{tasks[0], changed, changedAgain}
	slices.SortFunc(candidates, func(a, b ModelTask) int {
		left, _ := json.Marshal(a)
		right, _ := json.Marshal(b)
		return bytes.Compare(left, right)
	})
	for _, task := range got {
		if task.Task == tasks[0].Task && !bytes.Equal(mustTaskJSON(t, task), mustTaskJSON(t, candidates[0])) {
			t.Fatalf("dedupe kept input order instead of canonical row: %+v", task)
		}
	}
}

func TestSampleTasksCapsToValidRowsAndExcludesAuditor(t *testing.T) {
	tasks := pureAuditTasks(20)
	got, err := SampleTasks(tasks, 25, pureGateWindow, "")
	if err != nil || len(got) != 20 {
		t.Fatalf("capped sample = %d rows, %v", len(got), err)
	}
	auditorTask := tasks[0]
	auditorTask.Task = "auditor-task"
	auditorTask.Model = "example/auditor"
	got, err = SampleTasks(append(slices.Clone(tasks), auditorTask), 20, pureGateWindow, "example/auditor")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range got {
		if task.Model == "example/auditor" {
			t.Fatal("worker model appears in its own audit sample")
		}
	}
	if got := GateAudit(ModelHistory{Tasks: tasks}, pureGateWindow, "example/large"); got.Due || got.Reason != "insufficient_tasks" {
		t.Fatalf("auditor-only audit = %+v", got)
	}
}

func TestQualityGatesSkipUnknownModels(t *testing.T) {
	history := ModelHistory{Report: ModelsReport{Window: pureGateWindow, Models: []ModelQuality{
		{Model: "", Size: "all", Tagged: []ModelMiss{{Miss: "X1", Count: 40}}},
		{Model: "example/large", Size: "all", ConfirmedN: intPointerForQuality(30), Tagged: []ModelMiss{{Miss: "X1", Count: 30}}},
	}}}
	if got := GateTuner(history, false, nil); !got.Due || got.Model != "example/large" || got.Count != 30 {
		t.Fatalf("unknown model entered the tuner: %+v", got)
	}
	tasks := pureAuditTasks(20)
	unknown := tasks[0]
	unknown.Task = "unknown-model"
	unknown.Model = ""
	got, err := SampleTasks(append(slices.Clone(tasks), unknown), 30, pureGateWindow, "")
	if err != nil || len(got) != 20 {
		t.Fatalf("unknown-model sample = %d rows, %v", len(got), err)
	}
	for _, task := range got {
		if task.Model == "" {
			t.Fatal("unknown model entered the audit sample")
		}
	}
	if got := GateAudit(ModelHistory{Tasks: append(slices.Clone(tasks[:19]), unknown)}, pureGateWindow, ""); got.Due || got.Reason != "insufficient_tasks" {
		t.Fatalf("unknown model filled the audit gate: %+v", got)
	}
}

func TestSampleTasksNormalizesAttributionAndAuditor(t *testing.T) {
	tasks := pureAuditTasks(20)
	declared := tasks[0]
	declared.Task, declared.Model, declared.ModelStatus = "declared", " Example/Declared ", ModelDeclaredUnconfirmed
	all := append(slices.Clone(tasks), declared)
	got, err := SampleTasks(all, 20, pureGateWindow, " example/declared ")
	if err != nil || len(got) != 20 {
		t.Fatalf("normalized auditor = %d rows, %v", len(got), err)
	}
	for _, task := range got {
		if NormalizeModelID(task.Model) == "example/declared" || task.ModelStatus != ModelConfirmed {
			t.Fatalf("normalized task/auditor comparison failed: %+v", task)
		}
	}
	for _, status := range []string{"", ModelUnknown, "model_mismatch"} {
		bad := tasks[0]
		bad.Task, bad.ModelStatus = "bad-"+status, status
		if _, err := SampleTasks(append(slices.Clone(tasks[:19]), bad), 20, pureGateWindow, ""); !errors.Is(err, ErrModelSampleInsufficient) {
			t.Fatalf("status %q entered sample: %v", status, err)
		}
	}
	empty := tasks[0]
	empty.Task, empty.Model = "empty-model", " "
	if _, err := SampleTasks(append(slices.Clone(tasks[:19]), empty), 20, pureGateWindow, ""); !errors.Is(err, ErrModelSampleInsufficient) {
		t.Fatalf("empty model entered sample: %v", err)
	}
	for i := range tasks {
		tasks[i].Model, tasks[i].ModelStatus = " EXAMPLE/LARGE ", ModelDeclaredUnconfirmed
	}
	if _, err := SampleTasks(tasks, 20, pureGateWindow, " example/large "); !errors.Is(err, ErrModelSampleInsufficient) {
		t.Fatalf("normalized worker model could audit itself: %v", err)
	}
	for i := range tasks {
		tasks[i].Model, tasks[i].ModelStatus = "claude-opus-5-5", ModelConfirmed
	}
	if _, err := SampleTasks(tasks, 20, pureGateWindow, "opus"); !errors.Is(err, ErrModelSampleInsufficient) {
		t.Fatalf("alias-identified worker model could audit its native-ID work: %v", err)
	}
}

func TestSampleTasksRefusesSmallSamples(t *testing.T) {
	tasks := pureAuditTasks(19)
	if _, err := SampleTasks(tasks, 20, pureGateWindow, ""); !errors.Is(err, ErrModelSampleInsufficient) {
		t.Fatalf("small sample error = %v", err)
	}
	if _, err := SampleTasks(pureAuditTasks(20), 19, pureGateWindow, ""); err == nil {
		t.Fatal("sample below the audit minimum was accepted")
	}
}

func pureAuditTasks(n int) []ModelTask {
	tasks := make([]ModelTask, 0, n)
	for i := range n {
		verdict := "pass"
		final, rounds := "pass", 1
		if i%5 == 4 {
			verdict, final, rounds = "fix", "takeover", 2
		}
		size := []string{"L", "M", "S"}[i%3]
		at := pureGateWindow.Since.Add(time.Duration(i) * time.Minute)
		tasks = append(tasks, ModelTask{
			Task: fmt.Sprintf("task-%03d", i), Model: "example/large", ModelStatus: ModelConfirmed,
			Size: &size, FirstVerdict: &verdict, FinalVerdict: &final, SettledAt: &at, Rounds: rounds, DeliveredAt: &at,
		})
	}
	return tasks
}

func auditTaskIDs(tasks []ModelTask) []string {
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.Task)
	}
	return ids
}

func mustTaskJSON(t *testing.T, task ModelTask) []byte {
	t.Helper()
	data, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func stringPointerForQuality(value string) *string     { return &value }
func intPointerForQuality(value int) *int              { return &value }
func timePointerForQuality(value time.Time) *time.Time { return &value }
