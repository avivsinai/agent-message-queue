package main

import (
	"context"
	"errors"
	"log"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// submitDismissal runs the owner action of `amq-board dismiss` or `undismiss`
// for the page. It never sets AnyKind: the store refuses a message that asks
// for something.
func submitDismissal(ctx context.Context, store board.Store, env board.Env, q board.AnswerRequest) board.AnswerResult {
	kind, outcome, reason := "dismiss", "dismissed", "nothing was dismissed; reload the page, then try again"
	if q.Action == board.ActionRestoreMessages {
		kind, outcome, reason = "undismiss", "restored", "nothing was brought back; reload the page, then try again"
	}
	if notice := ownerAnswerNotice(env); notice != "" {
		return board.AnswerResult{Reason: notice}
	}
	keys, ok := q.MessageKeys()
	if !ok {
		return board.AnswerResult{Reason: reason}
	}
	if _, err := store.Apply(ctx, board.OwnerAction{Kind: kind, MessageKeys: keys}); err != nil {
		log.Printf("amq-board: %s: %q", kind, err)
		if errors.Is(err, board.ErrMessageNotPlain) {
			reason = board.ErrMessageNotPlain.Error()
		}
		return board.AnswerResult{Reason: reason}
	}
	return board.AnswerResult{OK: true, Outcome: outcome}
}
