package main

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestCheckPrintsUnrecordedOwnerMessageCount(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 15, 0, 0, time.UTC)
	created := now.Add(-15 * time.Minute).Format(time.RFC3339Nano)
	model := board.Model{Generation: 1, PublishedAt: now, GeneratedAt: now, InstructionsRead: true, Instructions: []board.OwnerInstruction{
		{ID: "capture-1", Type: "terminal_capture", State: "unpromoted", Created: created},
		{ID: "capture-2", Type: "terminal_capture", State: "unpromoted", Created: created},
	}}
	problems, err := board.Check(model, board.DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr := captureTestOutput(t, func() { _ = writeCheck(false, now, model, problems, nil) })
	want := "2 owner messages not recorded for at least 15 minutes; oldest 15m0s"
	if !strings.Contains(stdout, want) || stderr != "" {
		t.Fatalf("check stdout = %q, stderr = %q", stdout, stderr)
	}
}
