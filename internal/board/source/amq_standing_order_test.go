package source_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type standingOrderRunner string

func (r standingOrderRunner) Run(context.Context, string, []string) ([]byte, error) {
	return []byte(r), nil
}

func (r standingOrderRunner) RunLimited(_ context.Context, _ string, _ []string, _ int) ([]byte, error) {
	return []byte(r), nil
}

func TestCheckStandingOrderActiveRefusesWithdrawal(t *testing.T) {
	entries, err := json.Marshal([]thread.Entry{
		{ID: "order", From: "user", Kind: "decision", Thread: board.OrdersThread, Labels: []string{board.StandingOrderLabel}},
		{ID: "withdrawal", From: "user", Kind: "decision", Thread: board.OrdersThread, Labels: []string{board.WithdrawOrderLabel}, Refs: []string{"order"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	env := board.Env{Run: standingOrderRunner(entries)}
	if err := source.CheckStandingOrderActive(context.Background(), env, "/base", "order"); err == nil || err.Error() != "standing order is no longer active" {
		t.Fatalf("withdrawn order check = %v", err)
	}
}
