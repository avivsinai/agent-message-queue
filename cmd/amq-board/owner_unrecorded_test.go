package main

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestUnrecordedOwnerMessagesDoNotCreateCheckProblem(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 15, 0, 0, time.UTC)
	created := now.Add(-15 * time.Minute).Format(time.RFC3339Nano)
	model := board.Model{Generation: 1, PublishedAt: now, GeneratedAt: now, InstructionsRead: true, UnrecordedRead: true,
		Unrecorded: []board.OwnerCapture{{Created: created}, {Created: created}}}
	problems, err := board.Check(model, board.DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		if problem.Kind == board.ProblemInstructionOverdue {
			t.Fatalf("unrecorded information became a Floor problem: %#v", problem)
		}
	}
	code := -1
	stdout, stderr := captureTestOutput(t, func() { code = writeCheck(false, now, model, problems, nil) })
	if code != 0 || strings.Contains(stdout, "not recorded") || stderr != "" {
		t.Fatalf("check code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}
