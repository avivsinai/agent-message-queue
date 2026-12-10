package main

import (
	"bytes"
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
	source := func(_ board.Snapshot, _, _ time.Time) (board.ModelHistory, error) { return history, nil }
	for _, test := range []struct {
		name string
		opts modelsOptions
	}{
		{name: "amq-board models --json", opts: modelsOptions{since: "7d", json: true}},
		{name: "amq-board models --tasks --json", opts: modelsOptions{since: "7d", json: true, tasks: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output, stderr string
			output, stderr = captureTestOutput(t, func() {
				if code := modelsPublishedAt(test.opts, state, board.DefaultFileConfig(), board.Freshness{}, history.Report.Window.Until, source); code != 0 {
					t.Fatalf("exit = %d, stderr = %s", code, stderr)
				}
			})
			if strings.Contains(output, nativeID) || strings.Contains(stderr, nativeID) {
				t.Fatalf("native conversation leaked: stdout = %s\nstderr = %s", output, stderr)
			}
			if test.opts.tasks && bytes.Contains([]byte(output), []byte(`"findings":null`)) {
				t.Fatalf("findings is null: %s", output)
			}
		})
	}
}
