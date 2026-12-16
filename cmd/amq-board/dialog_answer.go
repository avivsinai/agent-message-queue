package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

type dialogCardReader func(context.Context, *board.Model, time.Time) error

// ownerDialog revalidates the published card, then leaves all request and
// phase checks to dialog.WriteBoardAnswer's pinned exclusive-create seam.
func ownerDialog(ctx context.Context, store board.Store, env board.Env, read dialogCardReader) board.SubmitDialogAnswer {
	return func(ctx context.Context, q board.AnswerRequest) board.AnswerResult {
		if result, refused := ownerAnswerPreflight(store, env, q); refused {
			return result
		}
		ctx, cancel := context.WithTimeout(ctx, answerTimeout)
		defer cancel()
		var result board.AnswerResult
		err := store.WithAnswerSnapshot(ctx, func(state board.Snapshot) {
			result = submitDialogAnswer(ctx, store, env, state, q, read)
		})
		if err != nil {
			return board.AnswerResult{Reason: "the published board or action lock is unavailable", Indeterminate: true}
		}
		return result
	}
}

func submitDialogAnswer(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, read dialogCardReader) board.AnswerResult {
	result := board.AnswerResult{}
	refuse := func(reason string) board.AnswerResult { result.Reason = reason; return result }
	if sessionguard.InAgentSession() {
		result.MarkOwnerIdentityRefusal()
		return refuse(boardOwnerIdentityRefusal)
	}
	if notice := ownerAnswerNotice(env); notice != "" {
		return refuse(notice)
	}
	cfg, warnings := loadConfig(env.Dir)
	if len(warnings) != 0 {
		return refuse("board configuration could not be read")
	}
	now := env.Now()
	if err := board.CheckFreshnessAt(state, cfg.Board, now, store.Freshness()); err != nil {
		return refuse("update first: the published view is stale")
	}
	model := state.ProjectFresh(cfg.Board, now, version, store.Freshness())
	if read == nil {
		return refuse("dialog state is unavailable; update the board")
	}
	if err := read(ctx, &model, now); err != nil {
		return refuse("dialog state could not be verified; update the board")
	}
	selected, ok := board.SelectDialog(model, q.Item)
	if !ok {
		return refuse("the dialog is not in the filtered open list; refresh the board")
	}
	answer := dialog.Answer{ID: selected.ID, Text: q.Text}
	if q.Option != "" {
		option, found := selected.Options[q.Option]
		if !found {
			return refuse("answer does not match the current dialog options; refresh the board")
		}
		answer.Option = option
	}
	dir, err := dialog.DirRead(selected.Binding)
	if err != nil {
		return refuse("dialog directory could not be verified; refresh the board")
	}
	if ctx.Err() != nil {
		return refuse("request ended before recording the answer")
	}
	err = dialog.WriteBoardAnswer(dir, q.Expect, answer, now)
	switch {
	case err == nil:
		result.ID, result.OK = selected.ID, true
		return result
	case errors.Is(err, dialog.ErrBoardApprovalRequired):
		log.Printf("amq-board: dialog=%q answer refused: signed owner approval required", selected.ID)
		result.MarkForbidden()
		return refuse("this answer requires signed owner approval; answer in terminal")
	case errors.Is(err, dialog.ErrBoardNoSuchChoice):
		return refuse("answer does not match the current dialog; refresh the board")
	case errors.Is(err, dialog.ErrBoardDialogChanged), errors.Is(err, dialog.ErrBoardDialogGone), errors.Is(err, dialog.ErrBoardAnswered):
		return refuse("the dialog changed or was already answered; refresh the board")
	default:
		log.Printf("amq-board: dialog=%q answer indeterminate: %q", selected.ID, err)
		result.Indeterminate = true
		return refuse("answer not recorded or already answered; refresh before retrying")
	}
}
