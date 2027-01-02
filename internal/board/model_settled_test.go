package board

import (
	"encoding/json"
	"errors"
	"fmt"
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

func TestModelHistoryExcludesBriefChangedRoundsFromCoderMetrics(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "marked-delivery", "alpha", "alpha-1", "handoff", 0,
		modelHistoryDelivery("marked-task", strings.Repeat("a", 40), "S"), "task:marked-task")
	for i, round := range []int{1, 2} {
		changeID := fmt.Sprintf("marked-change-%d", round)
		modelHistoryEvent(t, &state, created, changeID, "alpha", "alpha-lead", "status", 8+3*i, nil, "task:marked-task")
		review := modelHistoryReview("marked-task", "fix", round, false)
		review["brief_changed"] = changeID
		modelHistoryEvent(t, &state, created, fmt.Sprintf("marked-fix-%d", round), "alpha", "alpha-lead", "review_response", 10+2*i,
			review, "task:marked-task")
	}
	modelHistoryEvent(t, &state, created, "marked-pass", "alpha", "alpha-lead", "review_response", 13,
		modelHistoryReview("marked-task", "pass", 3, false), "task:marked-task")
	modelHistoryEvent(t, &state, created, "control-delivery", "alpha", "alpha-1", "handoff", 5,
		modelHistoryDelivery("control-task", strings.Repeat("b", 40), "S"), "task:control-task")
	for i, round := range []int{1, 2} {
		modelHistoryEvent(t, &state, created, fmt.Sprintf("control-fix-%d", round), "alpha", "alpha-lead", "review_response", 13+i,
			modelHistoryReview("control-task", "fix", round, false), "task:control-task")
	}
	modelHistoryEvent(t, &state, created, "control-pass", "alpha", "alpha-lead", "review_response", 15,
		modelHistoryReview("control-task", "pass", 3, false), "task:control-task")

	history, err := state.ModelHistory(created, created.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	tasks := modelHistoryTasksByID(history.Tasks)
	marked := tasks["marked-task"]
	if marked.Rounds != 1 || marked.FirstVerdict == nil || *marked.FirstVerdict != "pass" || marked.FinalVerdict == nil || *marked.FinalVerdict != "pass" || marked.fix {
		t.Fatalf("brief-changed task = %#v", marked)
	}
	control := tasks["control-task"]
	if control.Rounds != 3 || control.FirstVerdict == nil || *control.FirstVerdict != "fix" || !control.fix {
		t.Fatalf("unmarked control = %#v", control)
	}
	if len(history.Report.Models) != 1 || len(history.Findings) != 0 || len(history.reviewCycles) != 6 {
		t.Fatalf("history rows = %d, findings = %d, raw reviews = %d", len(history.Report.Models), len(history.Findings), len(history.reviewCycles))
	}
	row := history.Report.Models[0]
	if row.Tasks.PassFirst != 1 || row.Tasks.Fix != 1 || row.Rates.FirstPass == nil || *row.Rates.FirstPass != 0.5 || row.Rates.ReworkRoundsMean == nil || *row.Rates.ReworkRoundsMean != 2 {
		t.Fatalf("model metrics = %+v, rates = %+v", row.Tasks, row.Rates)
	}
	data, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"brief_changed_rounds":2`) {
		t.Fatalf("model row does not expose two brief-changed rounds: %s", data)
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &history.Report}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "Brief changes: 2 rounds") {
		t.Fatalf("model text hides brief-changed rounds: %s", text.String())
	}
}

func TestModelHistoryBriefChangedReviewOutcome(t *testing.T) {
	type reviewStep struct {
		verdict string
		round   int
		marked  bool
	}
	for _, test := range []struct {
		name                      string
		reviews                   []reviewStep
		first, final              string
		rounds, brief, modelBrief int
		settled                   bool
		awaitingReview, passFirst int
	}{
		{name: "marked fix after pass waits for review", reviews: []reviewStep{{verdict: "pass", round: 1}, {verdict: "fix", round: 2, marked: true}}, first: "pass", final: "fix", rounds: 1, brief: 1, modelBrief: 0, awaitingReview: 1},
		{name: "pass marked fix pass settles", reviews: []reviewStep{{verdict: "pass", round: 1}, {verdict: "fix", round: 2, marked: true}, {verdict: "pass", round: 3}}, first: "pass", final: "pass", rounds: 2, brief: 1, modelBrief: 1, settled: true, passFirst: 1},
		{name: "marked fix pass settles", reviews: []reviewStep{{verdict: "fix", round: 1, marked: true}, {verdict: "pass", round: 2}}, first: "pass", final: "pass", rounds: 1, brief: 1, modelBrief: 1, settled: true, passFirst: 1},
		{name: "unmarked review wins over later marked copy", reviews: []reviewStep{{verdict: "pass", round: 1}, {verdict: "fix", round: 1, marked: true}}, first: "pass", final: "pass", rounds: 1, settled: true, passFirst: 1},
		{name: "unmarked review wins over earlier marked copy", reviews: []reviewStep{{verdict: "fix", round: 1, marked: true}, {verdict: "pass", round: 1}}, first: "pass", final: "pass", rounds: 1, settled: true, passFirst: 1},
		{name: "all marked copies count once and wait", reviews: []reviewStep{{verdict: "fix", round: 1, marked: true}, {verdict: "fix", round: 1, marked: true}}, final: "fix", brief: 1, modelBrief: 0, awaitingReview: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "delivery", "alpha", "alpha-1", "handoff", 0,
				modelHistoryDelivery("task-one", strings.Repeat("a", 40), "S"), "task:task-one")
			for i, step := range test.reviews {
				review := modelHistoryReview("task-one", step.verdict, step.round, false)
				if step.marked {
					changeID := fmt.Sprintf("change-%d", i)
					modelHistoryEvent(t, &state, created, changeID, "alpha", "alpha-lead", "status", 2*i+1, nil, "task:task-one")
					review["brief_changed"] = changeID
				}
				modelHistoryEvent(t, &state, created, fmt.Sprintf("review-%d", i), "alpha", "alpha-lead", "review_response", 2*i+2,
					review, "task:task-one")
			}
			history, err := state.ModelHistory(created, created.Add(30*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if len(history.Tasks) != 1 || len(history.Report.Models) != 1 {
				t.Fatalf("tasks = %d, model rows = %d", len(history.Tasks), len(history.Report.Models))
			}
			task := history.Tasks[0]
			if test.first == "" && task.FirstVerdict != nil || test.first != "" && (task.FirstVerdict == nil || *task.FirstVerdict != test.first) {
				t.Fatalf("first verdict = %v, want %q", task.FirstVerdict, test.first)
			}
			if task.FinalVerdict == nil || *task.FinalVerdict != test.final || task.Rounds != test.rounds || task.BriefChangedRounds != test.brief || (task.SettledAt != nil) != test.settled {
				t.Fatalf("review outcome = %#v", task)
			}
			row := history.Report.Models[0]
			if row.BriefChangedRounds != test.modelBrief || row.Tasks.AwaitingReview != test.awaitingReview || row.Tasks.PassFirst != test.passFirst {
				t.Fatalf("model row = %+v", row)
			}
		})
	}
}

func TestModelHistoryVerifiesBriefChangedReference(t *testing.T) {
	for _, test := range []struct {
		name                 string
		value                any
		referenceID          string
		referenceTask        string
		referenceMinute      int
		referenceSession     string
		referenceNamespace   string
		referenceRoot        string
		referenceFrom        string
		referenceKind        string
		referenceContext     map[string]any
		referenceExtraLabels []string
		prunedReference      bool
		valid                bool
	}{
		{name: "message between delivery and review", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 1, valid: true},
		{name: "missing message", value: "missing-message"},
		{name: "message on another task", value: "change-message", referenceID: "change-message", referenceTask: "task-other", referenceMinute: 1},
		{name: "message in another session", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 1, referenceSession: "beta"},
		{name: "message in another root", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 1, referenceRoot: "/other-root"},
		{name: "message in another namespace", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 1, referenceNamespace: "other"},
		{name: "message from the delivering seat", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 1, referenceFrom: "alpha-1"},
		// Review finding: legacy delivery records must not excuse rework or bypass the delivery-seat guard.
		{name: "legacy handoff delivery", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 1, referenceFrom: "alpha-2", referenceKind: "handoff"},
		{name: "legacy review request delivery", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 1, referenceFrom: "alpha-2", referenceKind: "review_request"},
		// Review finding: every ordinary task label must agree with the referenced task.
		{name: "conflicting second task label", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 1, referenceContext: map[string]any{"task": "task-one"}, referenceExtraLabels: []string{"task:task-two"}},
		// Review finding: identical task labels are not conflicts and must still excuse the round.
		{name: "identical repeated task label", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 1, referenceExtraLabels: []string{"task:task-one"}, valid: true},
		{name: "message before delivery", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: -1},
		{name: "message at delivery", value: "change-message", referenceID: "change-message", referenceTask: "task-one"},
		{name: "message at review", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 2},
		{name: "message after review", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 3},
		{name: "legacy boolean is rework", value: true},
		{name: "history without the member is unchanged"},
		{name: "message outside retained history is rework", value: "change-message", referenceID: "change-message", referenceTask: "task-one", referenceMinute: 1, prunedReference: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "delivery", "alpha", "alpha-1", "handoff", 0,
				modelHistoryDelivery("task-one", strings.Repeat("a", 40), "S"), "task:task-one")
			if test.referenceID != "" {
				from := test.referenceFrom
				if from == "" {
					from = "alpha-lead"
				}
				kind := test.referenceKind
				if kind == "" {
					kind = "status"
				}
				modelHistoryEvent(t, &state, created, test.referenceID, "alpha", from, kind, test.referenceMinute, test.referenceContext, "task:"+test.referenceTask)
				key := state.BaseRoot + "#" + test.referenceID
				reference := state.Messages[key]
				reference.Labels = append(reference.Labels, test.referenceExtraLabels...)
				if test.referenceSession != "" {
					reference.Session = test.referenceSession
				}
				if test.referenceNamespace != "" {
					reference.Namespace = test.referenceNamespace
				}
				if test.referenceRoot != "" {
					reference.Root = test.referenceRoot
				}
				state.Messages[key] = reference
			}
			if test.prunedReference {
				delete(state.Messages, state.BaseRoot+"#"+test.referenceID)
				state.HistoryBaseline = created.Add(time.Minute)
			}
			review := modelHistoryReview("task-one", "fix", 1, false)
			if test.value != nil {
				review["brief_changed"] = test.value
			}
			modelHistoryEvent(t, &state, created, "review-fix", "alpha", "alpha-lead", "review_response", 2, review, "task:task-one")
			modelHistoryEvent(t, &state, created, "review-pass", "alpha", "alpha-lead", "review_response", 4,
				modelHistoryReview("task-one", "pass", 2, false), "task:task-one")

			history, err := state.ModelHistory(created, created.Add(30*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if len(history.Tasks) != 1 || len(history.reviewCycles) != 2 {
				t.Fatalf("tasks = %d, raw reviews = %d", len(history.Tasks), len(history.reviewCycles))
			}
			task := history.Tasks[0]
			wantRounds, wantBrief := 2, 0
			wantFirst := "fix"
			if test.valid {
				wantRounds, wantBrief, wantFirst = 1, 1, "pass"
			}
			if task.Rounds != wantRounds || task.BriefChangedRounds != wantBrief || task.FirstVerdict == nil || *task.FirstVerdict != wantFirst || task.fix != !test.valid {
				t.Fatalf("review outcome = %#v, want rounds %d, brief changes %d, first verdict %q", task, wantRounds, wantBrief, wantFirst)
			}
			taskData, err := json.Marshal(task)
			if err != nil {
				t.Fatal(err)
			}
			var taskFields map[string]any
			if err := json.Unmarshal(taskData, &taskFields); err != nil {
				t.Fatal(err)
			}
			if got, present := taskFields["brief_changed_rounds"]; !present || got != float64(wantBrief) {
				t.Fatalf("task brief-change count = %v (present %v), want %d", got, present, wantBrief)
			}
			if len(history.Report.Models) != 1 {
				t.Fatalf("model rows = %d", len(history.Report.Models))
			}
			modelData, err := json.Marshal(history.Report.Models[0])
			if err != nil {
				t.Fatal(err)
			}
			var modelFields map[string]any
			if err := json.Unmarshal(modelData, &modelFields); err != nil {
				t.Fatal(err)
			}
			wantRejected := 0
			if _, ok := test.value.(string); ok && !test.valid {
				wantRejected = 1
			}
			if got, present := modelFields["brief_changed_rejected"]; !present || got != float64(wantRejected) {
				t.Fatalf("rejected brief-change count = %v (present %v), want %d", got, present, wantRejected)
			}
		})
	}
}

func TestModelHistoryBriefChangedUsesJudgedDelivery(t *testing.T) {
	for _, test := range []struct {
		name              string
		changeAfterSecond bool
		wantRounds        int
		wantBrief         int
	}{
		{name: "change before the second delivery is rework", wantRounds: 3},
		{name: "change after the second delivery is a brief change", changeAfterSecond: true, wantRounds: 2, wantBrief: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "delivery-one", "alpha", "alpha-1", "handoff", 0,
				modelHistoryDelivery("task-one", strings.Repeat("a", 40), "S"), "task:task-one")
			modelHistoryEvent(t, &state, created, "review-one", "alpha", "alpha-lead", "review_response", 1,
				modelHistoryReview("task-one", "fix", 1, false), "task:task-one")
			if test.changeAfterSecond {
				modelHistoryEvent(t, &state, created, "delivery-two", "alpha", "alpha-1", "handoff", 2,
					modelHistoryDelivery("task-one", strings.Repeat("b", 40), "S"), "task:task-one")
				modelHistoryEvent(t, &state, created, "change-message", "alpha", "alpha-lead", "status", 3, nil, "task:task-one")
			} else {
				modelHistoryEvent(t, &state, created, "change-message", "alpha", "alpha-lead", "status", 2, nil, "task:task-one")
				modelHistoryEvent(t, &state, created, "delivery-two", "alpha", "alpha-1", "handoff", 3,
					modelHistoryDelivery("task-one", strings.Repeat("b", 40), "S"), "task:task-one")
			}
			review := modelHistoryReview("task-one", "fix", 2, false)
			review["brief_changed"] = "change-message"
			modelHistoryEvent(t, &state, created, "review-two", "alpha", "alpha-lead", "review_response", 4, review, "task:task-one")
			modelHistoryEvent(t, &state, created, "review-pass", "alpha", "alpha-lead", "review_response", 5,
				modelHistoryReview("task-one", "pass", 3, false), "task:task-one")

			history, err := state.ModelHistory(created, created.Add(30*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if len(history.Tasks) != 1 || len(history.reviewCycles) != 3 {
				t.Fatalf("tasks = %d, raw reviews = %d", len(history.Tasks), len(history.reviewCycles))
			}
			task := history.Tasks[0]
			if task.Rounds != test.wantRounds || task.BriefChangedRounds != test.wantBrief || task.FirstVerdict == nil || *task.FirstVerdict != "fix" {
				t.Fatalf("review outcome = %#v, want rounds %d and brief changes %d", task, test.wantRounds, test.wantBrief)
			}
		})
	}
}

func TestModelHistoryBriefChangedCannotReuseMessage(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "delivery", "alpha", "alpha-1", "handoff", 0,
		modelHistoryDelivery("task-one", strings.Repeat("a", 40), "S"), "task:task-one")
	modelHistoryEvent(t, &state, created, "change-message", "alpha", "alpha-lead", "status", 1, nil, "task:task-one")
	for i, round := range []int{1, 2} {
		review := modelHistoryReview("task-one", "fix", round, false)
		review["brief_changed"] = "change-message"
		modelHistoryEvent(t, &state, created, fmt.Sprintf("review-fix-%d", round), "alpha", "alpha-lead", "review_response", i+2, review, "task:task-one")
	}
	modelHistoryEvent(t, &state, created, "review-pass", "alpha", "alpha-lead", "review_response", 4,
		modelHistoryReview("task-one", "pass", 3, false), "task:task-one")

	history, err := state.ModelHistory(created, created.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Tasks) != 1 || len(history.reviewCycles) != 3 {
		t.Fatalf("tasks = %d, raw reviews = %d", len(history.Tasks), len(history.reviewCycles))
	}
	task := history.Tasks[0]
	if task.Rounds != 2 || task.BriefChangedRounds != 1 || task.FirstVerdict == nil || *task.FirstVerdict != "fix" {
		t.Fatalf("one change excused more than one review: %#v", task)
	}
	if len(history.Report.Models) != 1 {
		t.Fatalf("model rows = %d", len(history.Report.Models))
	}
	data, err := json.Marshal(history.Report.Models[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if got := fields["brief_changed_rejected"]; got != float64(1) {
		t.Fatalf("reused reference rejection count = %v, want 1", got)
	}
}

func TestModelHistoryBriefChangedUsesDeliverySendTime(t *testing.T) {
	for _, test := range []struct {
		name        string
		referenceID string
	}{
		{name: "delivery message itself", referenceID: "delivery"},
		{name: "message sent with the delivery record", referenceID: "change-message"},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			delivery := modelHistoryDelivery("task-one", strings.Repeat("a", 40), "S")
			delivery["merged_at"] = created.Format(time.RFC3339Nano)
			delivery["seat"] = "alpha-1"
			modelHistoryEvent(t, &state, created, "delivery", "alpha", "recorder", "handoff", 1, delivery, "task:task-one")
			if test.referenceID == "change-message" {
				modelHistoryEvent(t, &state, created, "change-message", "alpha", "alpha-lead", "status", 1, nil, "task:task-one")
			}
			review := modelHistoryReview("task-one", "fix", 1, false)
			review["brief_changed"] = test.referenceID
			modelHistoryEvent(t, &state, created, "review-fix", "alpha", "alpha-lead", "review_response", 2, review, "task:task-one")
			modelHistoryEvent(t, &state, created, "review-pass", "alpha", "alpha-lead", "review_response", 3,
				modelHistoryReview("task-one", "pass", 2, false), "task:task-one")

			history, err := state.ModelHistory(created, created.Add(30*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if len(history.Tasks) != 1 || len(history.reviewCycles) != 2 {
				t.Fatalf("tasks = %d, raw reviews = %d", len(history.Tasks), len(history.reviewCycles))
			}
			task := history.Tasks[0]
			if task.Rounds != 2 || task.BriefChangedRounds != 0 || task.FirstVerdict == nil || *task.FirstVerdict != "fix" {
				t.Fatalf("delivery-time reference excused the review: %#v", task)
			}
		})
	}
}

// Review finding: a change from any delivery seat can excuse its own rework.
func TestModelHistoryBriefChangedRejectsAnyDeliverySeat(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "delivery-one", "alpha", "alpha-1", "handoff", 0,
		modelHistoryDelivery("task-one", strings.Repeat("a", 40), "S"), "task:task-one")
	modelHistoryEvent(t, &state, created, "delivery-two", "alpha", "alpha-2", "handoff", 1,
		modelHistoryDelivery("task-one", strings.Repeat("b", 40), "S"), "task:task-one")
	modelHistoryEvent(t, &state, created, "change-message", "alpha", "alpha-1", "status", 2, nil, "task:task-one")
	review := modelHistoryReview("task-one", "fix", 1, false)
	review["brief_changed"] = "change-message"
	modelHistoryEvent(t, &state, created, "review-fix", "alpha", "alpha-lead", "review_response", 3, review, "task:task-one")
	modelHistoryEvent(t, &state, created, "review-pass", "alpha", "alpha-lead", "review_response", 4,
		modelHistoryReview("task-one", "pass", 2, false), "task:task-one")

	history, err := state.ModelHistory(created, created.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Tasks) != 1 || len(history.reviewCycles) != 2 {
		t.Fatalf("tasks = %d, raw reviews = %d", len(history.Tasks), len(history.reviewCycles))
	}
	task := history.Tasks[0]
	if task.Rounds != 2 || task.BriefChangedRounds != 0 || task.FirstVerdict == nil || *task.FirstVerdict != "fix" {
		t.Fatalf("a former delivery seat excused its round: %#v", task)
	}
}

// Review finding: an identical marked round becomes rework when its first copy sets the lower bound.
func TestModelHistoryBriefChangedAllowsSameRoundCopies(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "delivery", "alpha", "alpha-1", "handoff", 0,
		modelHistoryDelivery("task-one", strings.Repeat("a", 40), "S"), "task:task-one")
	modelHistoryEvent(t, &state, created, "change-message", "alpha", "alpha-lead", "status", 1, nil, "task:task-one")
	for i, id := range []string{"review-one", "review-copy"} {
		review := modelHistoryReview("task-one", "fix", 1, false)
		review["brief_changed"] = "change-message"
		modelHistoryEvent(t, &state, created, id, "alpha", "alpha-lead", "review_response", i+2, review, "task:task-one")
	}
	modelHistoryEvent(t, &state, created, "review-pass", "alpha", "alpha-lead", "review_response", 4,
		modelHistoryReview("task-one", "pass", 2, false), "task:task-one")

	history, err := state.ModelHistory(created, created.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Tasks) != 1 || len(history.reviewCycles) != 3 {
		t.Fatalf("tasks = %d, raw reviews = %d", len(history.Tasks), len(history.reviewCycles))
	}
	task := history.Tasks[0]
	if task.Rounds != 1 || task.BriefChangedRounds != 1 || task.FirstVerdict == nil || *task.FirstVerdict != "pass" {
		t.Fatalf("a same-round copy changed the outcome: %#v", task)
	}
	if history.Report.Models[0].BriefChangedRejected != 0 {
		t.Fatalf("same-round copy was rejected: %+v", history.Report.Models[0])
	}
}

// Review finding: a redelivered delivery record can pose as a later brief change.
func TestModelHistoryBriefChangedRejectsDeliveredEvent(t *testing.T) {
	state, created := modelHistoryFixture(t)
	delivery := modelHistoryDelivery("task-one", strings.Repeat("a", 40), "S")
	delivery["merged_at"] = created.Format(time.RFC3339Nano)
	delivery["seat"] = "alpha-1"
	modelHistoryEvent(t, &state, created, "delivery", "alpha", "recorder", "handoff", 0, delivery, "task:task-one")
	modelHistoryEvent(t, &state, created, "delivery-copy", "alpha", "recorder", "handoff", 1, delivery, "task:task-one")
	review := modelHistoryReview("task-one", "fix", 1, false)
	review["brief_changed"] = "delivery-copy"
	modelHistoryEvent(t, &state, created, "review-fix", "alpha", "alpha-lead", "review_response", 2, review, "task:task-one")
	modelHistoryEvent(t, &state, created, "review-pass", "alpha", "alpha-lead", "review_response", 3,
		modelHistoryReview("task-one", "pass", 2, false), "task:task-one")

	history, err := state.ModelHistory(created, created.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Tasks) != 1 || len(history.reviewCycles) != 2 {
		t.Fatalf("tasks = %d, raw reviews = %d", len(history.Tasks), len(history.reviewCycles))
	}
	task := history.Tasks[0]
	if task.Rounds != 2 || task.BriefChangedRounds != 0 || task.FirstVerdict == nil || *task.FirstVerdict != "fix" {
		t.Fatalf("a delivery record excused its review: %#v", task)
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
