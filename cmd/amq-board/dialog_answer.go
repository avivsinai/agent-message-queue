package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

type dialogCardReader func(context.Context, *board.Model, time.Time) error
type dialogApprovalOpener func(board.ToolApprovalRoute) (gateApprovalHandle, error)

func bindDialogSignoff(model board.Model, q board.AnswerRequest, credentialID string, open dialogApprovalOpener) (board.DialogSignoffBinding, error) {
	selected, ok := board.SelectDialog(model, q.Item)
	if !ok {
		if proof, signed := q.BoardApproval(); signed {
			requestID, toolCallID := proof.Request()
			selected, ok = board.SelectDialogApprovalReplay(model, requestID, toolCallID)
		}
	}
	if !ok || selected.ApprovalRoute == nil {
		return board.DialogSignoffBinding{}, errors.New("dialog approval identity changed; refresh the board")
	}
	handle, err := openDialogApproval(selected, open)
	if err != nil {
		return board.DialogSignoffBinding{}, err
	}
	defer func() { _ = handle.close() }()
	record, err := handle.store.View(selected.ApprovalRequest, model.GeneratedAt)
	if err != nil || !dialogRecordMatches(record, selected) {
		return board.DialogSignoffBinding{}, errors.New("dialog approval identity changed; refresh the board")
	}
	return board.DialogAnswerBinding(q, selected, record.ToolDigest, credentialID)
}

func openDialogApproval(selected board.InboxDialog, open dialogApprovalOpener) (gateApprovalHandle, error) {
	if open == nil || selected.ApprovalRoute == nil {
		return gateApprovalHandle{}, errors.New("dialog approval state is unavailable; update the board")
	}
	handle, err := open(*selected.ApprovalRoute)
	if err != nil || handle.store == nil || handle.close == nil {
		return gateApprovalHandle{}, errors.New("dialog approval state is unavailable; update the board")
	}
	return handle, nil
}

func dialogRecordMatches(record actiongate.Request, selected board.InboxDialog) bool {
	return record.ID == selected.ApprovalRequest && record.ToolCallID == selected.ToolCallID &&
		record.DialogBinding == selected.Binding && record.DialogID == selected.ID && record.ToolDigest != ""
}

// ownerDialog keeps ordinary writes on the pinned dialog seam. A signed Allow
// uses the same fresh route-scoped approval record as its passkey binding.
func ownerDialog(ctx context.Context, store board.Store, env board.Env, open dialogApprovalOpener, read dialogCardReader) board.SubmitDialogAnswer {
	return func(ctx context.Context, q board.AnswerRequest) board.AnswerResult {
		if result, refused := ownerAnswerPreflight(store, env, q); refused {
			return result
		}
		ctx, cancel := context.WithTimeout(ctx, answerTimeout)
		defer cancel()
		var result board.AnswerResult
		err := store.WithAnswerSnapshot(ctx, func(state board.Snapshot) {
			result = submitDialogAnswer(ctx, store, env, state, q, open, read)
		})
		if err != nil {
			return board.AnswerResult{Reason: "the published board or action lock is unavailable", Indeterminate: true}
		}
		return result
	}
}

func submitDialogAnswer(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, open dialogApprovalOpener, read dialogCardReader) board.AnswerResult {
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
	proof, signed := q.BoardApproval()
	if !ok && signed {
		requestID, toolCallID := proof.Request()
		selected, ok = board.SelectDialogApprovalReplay(model, requestID, toolCallID)
	}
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
	if signed {
		if selected.ApprovalOption == "" || q.Option != selected.ApprovalOption {
			result.MarkForbidden()
			return refuse("this dialog answer does not match signed owner approval")
		}
		if err := q.CheckSignoffGuard(ctx); err != nil {
			result.MarkForbidden()
			return refuse("passkey verification expired; answer again")
		}
		_, _, _, credential, _ := proof.Values()
		fresh, err := bindDialogSignoff(model, q, credential, open)
		if err != nil {
			return refuse(err.Error())
		}
		requestID, toolCallID := proof.Request()
		receipt, signedDigest, toolDigest, _, _ := proof.Values()
		if requestID != fresh.RequestID || toolCallID != fresh.ToolCallID || receipt != fresh.Digest ||
			signedDigest != fresh.Digest || toolDigest != fresh.ToolDigest {
			return refuse("the dialog changed after signed approval; refresh the board")
		}
		handle, err := openDialogApproval(selected, open)
		if err != nil {
			return refuse(err.Error())
		}
		defer func() { _ = handle.close() }()
		commitNow := env.Now()
		if err := q.CheckSignoffDeadline(commitNow); err != nil {
			result.MarkForbidden()
			return refuse(err.Error())
		}
		auth, err := handle.store.RecordBoardApproval(fresh.RequestID, fresh.ToolCallID, proof, commitNow, func() (time.Time, error) {
			now := env.Now()
			if err := q.CheckSignoffDeadline(now); err != nil {
				return time.Time{}, err
			}
			return now, nil
		})
		if errors.Is(err, board.ErrSignoffDeadline) {
			result.MarkForbidden()
			return refuse(board.ErrSignoffDeadline.Error())
		}
		if errors.Is(err, actiongate.ErrBoardDecisionConflict) {
			return refuse("the dialog changed or was already answered; refresh the board")
		}
		if err != nil || auth.RequestID != fresh.RequestID || auth.Decision != gate.Allow {
			log.Printf("amq-board: dialog=%q signed approval indeterminate: %q", selected.ID, err)
			result.Indeterminate = true
			return refuse("answer not recorded or already answered; refresh before retrying")
		}
		result.ID, result.OK, result.Replayed = selected.ID, true, auth.Replayed
		return result
	}
	if selected.ApprovalRequest != "" && q.Option == selected.ApprovalOption {
		result.MarkForbidden()
		return refuse("this answer requires signed owner approval; answer in terminal")
	}
	if selected.ApprovalRequest != "" {
		if selected.DenialOption == "" || q.Option != selected.DenialOption {
			result.MarkForbidden()
			return refuse("this dialog option is not Deny; answer in terminal")
		}
		handle, err := openDialogApproval(selected, open)
		if err != nil {
			return refuse(err.Error())
		}
		defer func() { _ = handle.close() }()
		record, err := handle.store.View(selected.ApprovalRequest, now)
		if err != nil || !dialogRecordMatches(record, selected) {
			return refuse("dialog approval identity changed; refresh the board")
		}
		auth, err := handle.store.RecordBoardDenial(selected.ApprovalRequest, selected.ToolCallID, selected.Digest, record.ToolDigest, now)
		if errors.Is(err, actiongate.ErrBoardDecisionConflict) {
			return refuse("the dialog changed or was already answered; refresh the board")
		}
		if err != nil || auth.RequestID != selected.ApprovalRequest || auth.Decision != gate.Deny {
			log.Printf("amq-board: dialog=%q denial indeterminate: %q", selected.ID, err)
			result.Indeterminate = true
			return refuse("answer not recorded or already answered; refresh before retrying")
		}
		result.ID, result.OK = selected.ID, true
		return result
	}
	if selected.ApprovalRoute != nil {
		return refuse("passkey proof does not match an ordinary dialog answer")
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
