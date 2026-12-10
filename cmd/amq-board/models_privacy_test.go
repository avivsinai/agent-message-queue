package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestModelsCommandsExcludeNativeConversationIDs(t *testing.T) {
	const nativeID = "fixture-private-cli-native-session-243188"
	at := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	delivered := at.Add(-12 * time.Hour)
	state := modelsCommandSnapshot(board.Message{
		Key: "fixture-native-model-event", ID: "fixture-native-model-event",
		Session: "fixture-coop", From: "fixture-seat", Kind: "delivered",
		Created: delivered.Format(time.RFC3339Nano), Labels: []string{"task:privacy-cli-task"},
		Context: map[string]any{
			"event": "delivered", "task": "privacy-cli-task",
			"sha": strings.Repeat("a", 40), "size": "S",
		},
	})
	state.PublishedAt = at
	state.HistoryBaseline = at.Add(-8 * 24 * time.Hour)
	state.ModelObservations = []boardusage.ModelObservation{{
		Session: "fixture-coop", Handle: "fixture-seat", Harness: boardusage.Pi,
		ConversationID: nativeID, At: delivered, Model: "fixture-model",
	}}
	state.Input.Results[0].Result.AMQ = &board.AMQContext{Conversations: []board.Conversation{{
		Session: "fixture-coop", Handle: "fixture-seat", Provider: boardusage.Pi,
		ID: nativeID, State: "ready", SessionFile: "/fixture/native/" + nativeID + ".jsonl",
	}}}
	history, err := state.ModelHistory(at.Add(-7*24*time.Hour), at)
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Tasks) != 1 {
		t.Fatal("native privacy fixture did not project its typed task")
	}
	// Reach the valid sample boundary, retaining the typed native-evidence task.
	typed := history.Tasks[0]
	history.Tasks = modelsCommandTasks(history.Report, board.ModelsAuditTaskThreshold)
	history.Tasks[0] = typed
	history.Tasks[0].Model, history.Tasks[0].ModelStatus = "fixture-model", board.ModelConfirmed
	history.Tasks[0].ModelReason = "fixture confirmed at delivery"
	history.Tasks[0].DeliveredAt = &delivered
	verdict := "pass"
	history.Tasks[0].FirstVerdict, history.Tasks[0].FinalVerdict = &verdict, &verdict
	history.Tasks[0].SettledAt = &delivered
	history.Tasks[0].Rounds = 1
	repoPath := "/fixture/private-cli-task-repository"
	history.Tasks[0].Repo = &repoPath
	source := func(_ board.Snapshot, _, _ time.Time) (board.ModelHistory, error) { return history, nil }
	for _, test := range []struct {
		name string
		opts modelsOptions
	}{
		{name: "amq-board models --json", opts: modelsOptions{since: "7d", json: true}},
		{name: "amq-board models --tasks --json", opts: modelsOptions{since: "7d", json: true, tasks: true}},
		{name: "amq-board models --gate tuner --json", opts: modelsOptions{since: "7d", json: true, gate: "tuner"}},
		{name: "amq-board models --gate audit --json", opts: modelsOptions{since: "7d", json: true, gate: "audit"}},
		{name: "amq-board models --tasks --sample 20 --json", opts: modelsOptions{since: "7d", json: true, tasks: true, sample: board.ModelsAuditTaskThreshold}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output, stderr string
			output, stderr = captureTestOutput(t, func() {
				if code := modelsPublishedAt(test.opts, state, board.DefaultFileConfig(), board.Freshness{}, history.Report.Window.Until, source); code != 0 && (test.opts.gate == "" || code != exitModelsGateNotDue) {
					t.Fatalf("exit = %d, stderr = %s", code, stderr)
				}
			})
			if strings.Contains(output, nativeID) || strings.Contains(stderr, nativeID) {
				t.Fatalf("native conversation leaked: stdout = %s\nstderr = %s", output, stderr)
			}
			if !json.Valid([]byte(output)) {
				t.Fatalf("output is not JSON: %s", output)
			}
			if test.opts.tasks && bytes.Contains([]byte(output), []byte(`"findings":null`)) {
				t.Fatalf("findings is null: %s", output)
			}
			if test.opts.tasks && !strings.Contains(output, `"repo": "`+repoPath+`"`) {
				t.Fatalf("JSON task detail lost the approved repository path: %s", output)
			}
		})
	}
	t.Run("amq-board models --tasks without --json", func(t *testing.T) {
		var output, stderr string
		output, stderr = captureTestOutput(t, func() {
			_, code := parseModelsOptions([]string{"--tasks"})
			if code != exitUsage {
				t.Fatalf("exit = %d, want usage refusal", code)
			}
		})
		if output != "" || stderr != "amq-board models: --tasks needs --json\n" {
			t.Fatalf("text task rows escaped the JSON-only contract: stdout = %q, stderr = %q", output, stderr)
		}
	})
}
