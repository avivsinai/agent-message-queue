package board

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Regresses bead agent-message-queue-znod6: a seat that used one model since
// before its task, or another model than the declared one, had no known model.
func TestReportsNameTheModelsThatDidATask(t *testing.T) {
	type use struct {
		conversation string
		minute       int
		model        string
	}
	for name, tc := range map[string]struct {
		handle, second        string // second is another conversation of the seat
		uses                  []use
		model, status, reason string
		models                []any
	}{
		"used since before the start":      {handle: "alpha-2", uses: []use{{"native-2", 2, "model-x"}}, model: "model-x", status: "observed"},
		"two models in the task":           {handle: "alpha-2", uses: []use{{"native-2", 2, "model-x"}, {"native-2", 25, "model-y"}}, status: "unknown", reason: "mixed_models", models: []any{"model-x", "model-y"}},
		"changes outside the task":         {handle: "alpha-2", uses: []use{{"native-2", 2, "model-x"}, {"native-2", 10, "model-y"}, {"native-2", 31, "model-z"}}, model: "model-y", status: "observed"},
		"two conversations, two models":    {handle: "alpha-2", second: "native-3", uses: []use{{"native-2", 2, "model-x"}, {"native-3", 3, "model-y"}}, status: "unknown", reason: "mixed_models", models: []any{"model-x", "model-y"}},
		"declared differs from observed":   {handle: "alpha-1", uses: []use{{"native-1", 2, "model-x"}}, model: "model-x", status: "observed"},
		"native name is not safe to print": {handle: "alpha-2", uses: []use{{"native-2", 2, "/private/model"}}, status: "unknown", reason: "seat_not_declared"},
	} {
		t.Run(name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			result := &state.Input.Results[0].Result
			result.Roster = append(result.Roster, RosterEntry{Session: "alpha", Handle: "alpha-2", StartedAt: created})
			for _, id := range []string{"native-2", tc.second} {
				if id != "" {
					result.AMQ.Conversations = append(result.AMQ.Conversations, Conversation{Session: "alpha", Handle: "alpha-2", Provider: "native-harness", ID: id, State: "ready"})
				}
			}
			state.ModelObservations = nil
			for _, use := range tc.uses {
				state.ModelObservations = append(state.ModelObservations, usage.ModelObservation{
					Harness: "native-harness", ConversationID: use.conversation, At: created.Add(time.Duration(use.minute) * time.Minute), Model: use.model,
				})
			}
			modelHistoryEvent(t, &state, created, "dispatch", "alpha", "alpha-lead", format.KindTodo, 20, map[string]any{"task_ref": "t-model"})
			opener := state.Messages[state.BaseRoot+"#dispatch"]
			opener.Thread, opener.To = format.DispatchThreadID("t-model"), []string{tc.handle}
			state.Messages[opener.Key] = opener
			modelHistoryEvent(t, &state, created, "delivery", "alpha", tc.handle, "handoff", 30, modelHistoryDelivery("t-model", strings.Repeat("a", 40), "S"))
			until := created.Add(time.Hour)

			history, err := state.ModelHistory(created, until)
			if err != nil || len(history.Tasks) != 1 {
				t.Fatalf("history = %+v, %v", history, err)
			}
			if task := history.Tasks[0]; task.Model != tc.model || task.ModelStatus != tc.status || task.ModelReason != tc.reason {
				t.Errorf("models task = %q %q %q", task.Model, task.ModelStatus, task.ModelReason)
			}
			rows := deliveryRowsJSON(t, state, created, until)
			want := map[string]any{"model_status": tc.status}
			if tc.model != "" {
				want["model"] = tc.model
			}
			if tc.reason != "" {
				want["model_reason"] = tc.reason
			}
			if tc.models != nil {
				want["models"] = tc.models
			}
			got := map[string]any{}
			for _, field := range []string{"model", "model_status", "model_reason", "models"} {
				if value, ok := rows[0][field]; ok {
					got[field] = value
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("retro row = %v, want %v", got, want)
			}
		})
	}
}

func deliveryRowsJSON(t *testing.T, state Snapshot, since, until time.Time) []map[string]any {
	t.Helper()
	data, err := json.Marshal(state.deliveryHistory(since, until, until).Rows)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(data, &rows); err != nil || len(rows) == 0 {
		t.Fatalf("delivery rows = %s, %v", data, err)
	}
	return rows
}

func TestReportsKeepTheModelsOfTwoSeatsAndTheirReviewersApart(t *testing.T) {
	state, created := modelHistoryFixture(t)
	state.ModelObservations = nil
	for id, model := range map[string]string{"native-1": "model-x", "native-lead": "model-r", "native-beta": "model-b"} {
		state.ModelObservations = append(state.ModelObservations, usage.ModelObservation{Harness: "native-harness", ConversationID: id, At: created.Add(time.Minute), Model: model})
	}
	for minute, seat := range map[int][2]string{30: {"alpha", "alpha-1"}, 40: {"beta", "beta-1"}} {
		task := "t-" + seat[0]
		modelHistoryEvent(t, &state, created, "d-"+task, seat[0], seat[1], "handoff", minute, modelHistoryDelivery(task, strings.Repeat("a", 40), "S"), "task:"+task)
		modelHistoryEvent(t, &state, created, "r-"+task, seat[0], seat[0]+"-lead", "review_response", minute+1, modelHistoryReview(task, "pass", 1, false), "task:"+task)
	}
	history, err := state.ModelHistory(created, created.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]ModelQuality{}
	for _, row := range history.Report.Models {
		rows[row.Model] = row
	}
	if len(rows) != 2 || rows["model-x"].Tasks.Delivered != 1 || *rows["model-x"].ConfirmedN != 0 || *rows["model-b"].ConfirmedN != 1 {
		t.Fatalf("model rows = %+v", history.Report.Models)
	}
	if got := modelsAttribution(rows["model-x"]); got.Detail != "1 observed · 0 declared unconfirmed" {
		t.Errorf("observed row prints %+v", got)
	}
	got := map[any][4]any{}
	for _, row := range deliveryRowsJSON(t, state, created, created.Add(time.Hour)) {
		review := row["review"].(map[string]any)
		got[row["seat"]] = [4]any{row["model"], review["reviewer"], review["reviewer_model"], review["reviewer_model_status"]}
	}
	want := map[any][4]any{
		"alpha-1": {"model-x", "alpha-lead", "model-r", "observed"},
		"beta-1":  {"model-b", "beta-lead", "lead-model-b", "declared_unconfirmed"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("delivery rows = %v, want %v", got, want)
	}
}
