package main

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Field, 2026-11-25: the board showed a 40-hour-old snapshot as current; old retro
// omitted 110 recent requests and still reported success. Retro uses check's exact
// publication refusal instead.
func TestRetroRefusesTheSameOldSnapshot(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	state := board.Snapshot{Generation: 8571, PublishedAt: now.Add(-40 * time.Hour), Input: board.Input{Config: board.DefaultConfig()}}
	code := 0
	got := captureTestStderr(t, func() {
		code = retroPublished(state, board.FileConfig{Board: board.DefaultConfig()}, "72h", false, now)
	})
	if code != exitGeneral {
		t.Fatalf("retro exit=%d want 1", code)
	}
	if got != "amq-board retro: the board snapshot is 40 h old; run amq-board sync first\n" {
		t.Fatalf("stderr=%q", got)
	}
}
