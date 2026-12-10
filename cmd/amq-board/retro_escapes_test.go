package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestRetroEscapeJSONIncludesLineageWithoutBodies(t *testing.T) {
	fixture := retroCommandFixture()
	at := fixture.PublishedAt.Add(-24 * time.Hour)
	review := retroCommandMessage("review-escape", "status", "quality", "alice", []string{"worker"}, "s1", at)
	review.Labels = []string{"task:origin-1"}
	review.Context = map[string]any{"event": "reviewed", "task": "origin-1", "verdict": "pass", "round": float64(1), "findings": []any{}, "false_done": false}
	fix := retroCommandMessage("fix-escape", "status", "quality", "worker", []string{"alice"}, "s1", at.Add(time.Hour))
	fix.Labels = []string{"task:fix-1", "fix-of:origin-1"}
	fix.Context = map[string]any{"event": "delivered", "task": "fix-1", "sha": "0123456789abcdef0123456789abcdef01234567", "size": "M"}
	fix.Body = "private finding body"
	fixture.Messages[review.Key] = review
	fixture.Messages[fix.Key] = fix

	output := captureTestStdout(t, func() {
		if code := retroPublishedAt(fixture, board.FileConfig{Board: fixture.Input.Config}, "14d", true, false, board.Freshness{}, fixture.PublishedAt); code != 0 {
			t.Fatalf("retro JSON exit = %d", code)
		}
	})
	var got struct {
		Escapes board.RetroEscapeSummary `json:"escapes"`
	}
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatal(err)
	}
	if got.Escapes.Matched != 1 || got.Escapes.Total != 1 || got.Escapes.Unknown != 0 || len(got.Escapes.Leads) != 1 {
		t.Fatalf("escapes JSON = %s", output)
	}
	event := got.Escapes.Leads[0].Events[0]
	if len(event.FixEventIDs) != 1 || event.FixEventIDs[0] != "fix-escape" || len(event.ReviewEventIDs) != 1 || event.ReviewEventIDs[0] != "review-escape" {
		t.Fatalf("source event IDs = %+v", event)
	}
	if strings.Contains(output, "private finding body") {
		t.Fatal("retro JSON leaked a source message body")
	}
}
