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

func modelUse(created time.Time, conversation, model string, from, to int, subagent bool) usage.ModelUse {
	at := func(minute int) time.Time { return created.Add(time.Duration(minute) * time.Minute) }
	return usage.ModelUse{Harness: usage.Pi, ConversationID: conversation, Model: model, Subagent: subagent, From: at(from), To: at(to), Uses: 1}
}

// Regresses bead agent-message-queue-znod6: a task had no known model when
// its seat's conversation was no longer listed, or had used another model than
// the declared one. The task here runs from minute 20 to minute 30.
func TestReportsNameTheModelsThatDidATask(t *testing.T) {
	type use struct {
		conversation, model string
		from, to            int
		subagent            bool
	}
	for name, tc := range map[string]struct {
		handle string
		listed string // a conversation that the board still lists
		uses   []use
		want   map[string]any
	}{
		"one model, conversation not listed": {handle: "alpha-2", uses: []use{{"one", "model-x", 2, 25, false}},
			want: map[string]any{"model": "model-x", "model_status": "observed"}},
		"two models in the task": {handle: "alpha-2", uses: []use{{"one", "model-x", 2, 21, false}, {"one", "model-y", 25, 40, false}},
			want: map[string]any{"model_status": "unknown", "model_reason": "mixed_models", "models": []any{"model-x", "model-y"}}},
		"other models outside the task": {handle: "alpha-2", uses: []use{{"one", "model-x", 2, 19, false}, {"one", "model-y", 20, 30, false}, {"two", "model-z", 31, 40, false}},
			want: map[string]any{"model": "model-y", "model_status": "observed"}},
		"subagents are helpers": {handle: "alpha-2", uses: []use{{"one", "model-x", 2, 25, false}, {"one", "model-h", 22, 23, true}},
			want: map[string]any{"model": "model-x", "model_status": "observed", "helper_models": []any{"model-h"}}},
		"declared differs from observed": {handle: "alpha-1", uses: []use{{"one", "model-x", 2, 25, false}},
			want: map[string]any{"model": "model-x", "model_status": "observed"}},
		"no use in the task's time": {handle: "alpha-2", uses: []use{{"one", "model-x", 2, 19, false}},
			want: map[string]any{"model_status": "unknown", "model_reason": "no_use_recorded"}},
		"conversation began later": {handle: "alpha-2", listed: "one", uses: []use{{"one", "model-x", 31, 40, false}},
			want: map[string]any{"model_status": "unknown", "model_reason": "conversation_unknown"}},
	} {
		t.Run(name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			result := &state.Input.Results[0].Result
			result.Roster = append(result.Roster, RosterEntry{Session: "alpha", Handle: "alpha-2", StartedAt: created})
			if tc.listed != "" {
				result.AMQ.Conversations = append(result.AMQ.Conversations, Conversation{Session: "alpha", Handle: tc.handle, Provider: usage.Pi, ID: tc.listed, State: "stopped"})
			}
			state.ModelUses = usage.ModelUses{}
			for _, use := range tc.uses {
				seat := "alpha/" + tc.handle
				state.ModelUses[seat] = append(state.ModelUses[seat], modelUse(created, use.conversation, use.model, use.from, use.to, use.subagent))
			}
			modelHistoryEvent(t, &state, created, "dispatch", "alpha", "alpha-lead", format.KindTodo, 20, map[string]any{"task_ref": "t-model"})
			opener := state.Messages[state.BaseRoot+"#dispatch"]
			opener.Thread, opener.To = format.DispatchThreadID("t-model"), []string{tc.handle}
			state.Messages[opener.Key] = opener
			modelHistoryEvent(t, &state, created, "delivery", "alpha", tc.handle, "handoff", 30, modelHistoryDelivery("t-model", strings.Repeat("a", 40), "S"))
			until := created.Add(time.Hour)

			got := map[string]any{}
			for _, field := range []string{"model", "model_status", "model_reason", "models", "helper_models"} {
				if value, ok := deliveryRowsJSON(t, state, created, until)[0][field]; ok {
					got[field] = value
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("retro row = %v, want %v", got, tc.want)
			}
			history, err := state.ModelHistory(created, until)
			if err != nil || len(history.Tasks) != 1 {
				t.Fatalf("history = %+v, %v", history, err)
			}
			model, _ := tc.want["model"].(string)
			reason, _ := tc.want["model_reason"].(string)
			if task := history.Tasks[0]; task.Model != model || task.ModelStatus != tc.want["model_status"] || task.ModelReason != reason {
				t.Errorf("models task = %q %q %q", task.Model, task.ModelStatus, task.ModelReason)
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
	state.ModelUses = usage.ModelUses{
		"alpha/alpha-1": {modelUse(created, "one", "model-x", 1, 40, false)},
		"beta/beta-1":   {modelUse(created, "two", "model-b", 1, 40, false)},
		// The review runs from minute 25 to minute 31.
		"alpha/alpha-lead": {modelUse(created, "three", "model-old", 1, 24, false), modelUse(created, "three", "model-r", 25, 30, false)},
	}
	modelHistoryEvent(t, &state, created, "review-ask", "alpha", "alpha-1", format.KindReviewRequest, 25, map[string]any{"task_ref": "t-alpha"})
	ask := state.Messages[state.BaseRoot+"#review-ask"]
	ask.To = []string{"alpha-lead"}
	state.Messages[ask.Key] = ask
	for minute, seat := range map[int][2]string{30: {"alpha", "alpha-1"}, 40: {"beta", "beta-1"}} {
		task := "t-" + seat[0]
		modelHistoryEvent(t, &state, created, "d-"+task, seat[0], seat[1], "handoff", minute, modelHistoryDelivery(task, strings.Repeat("a", 40), "S"), "task:"+task)
		modelHistoryEvent(t, &state, created, "r-"+task, seat[0], seat[0]+"-lead", "review_response", minute+1, modelHistoryReview(task, "pass", 1, false), "task:"+task)
	}
	answer := state.Messages[state.BaseRoot+"#r-t-alpha"]
	answer.Refs = []string{"review-ask"}
	state.Messages[answer.Key] = answer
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
