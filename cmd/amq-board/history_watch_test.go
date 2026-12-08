package main

import (
	"context"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestWatchRunsHistoryAfterFactsPublication(t *testing.T) {
	s, state := newWatchFixture(t, nil)
	var order []string
	s.acquire = func(context.Context) (board.Snapshot, error) {
		order = append(order, "publish")
		return state, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.history = func(ctx context.Context) {
		order = append(order, "history")
		cancel()
	}
	if code := s.await(ctx); code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	if strings.Join(order, ",") != "publish,history" {
		t.Fatalf("turn order = %v", order)
	}
}
