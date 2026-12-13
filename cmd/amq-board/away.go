package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func submitAway(ctx context.Context, store board.Store, request board.AnswerRequest) board.AnswerResult {
	if request.Action == board.ActionReturnAway {
		if err := store.ReturnAway(ctx); err != nil {
			return board.AnswerResult{Reason: "return was not recorded"}
		}
		return board.AnswerResult{OK: true, Outcome: "away_returned"}
	}
	var input struct {
		StartedAt string `json:"started_at"`
		Until     string `json:"until"`
	}
	decoder := json.NewDecoder(bytes.NewBufferString(request.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return board.AnswerResult{Reason: "away was not set"}
	}
	if _, err := decoder.Token(); err != io.EOF {
		return board.AnswerResult{Reason: "away was not set"}
	}
	start, startErr := time.Parse(time.RFC3339Nano, input.StartedAt)
	until, untilErr := time.Parse(time.RFC3339Nano, input.Until)
	if startErr != nil || untilErr != nil {
		return board.AnswerResult{Reason: "away was not set"}
	}
	if err := store.StartAway(ctx, start, until); err != nil {
		return board.AnswerResult{Reason: "away was not set"}
	}
	return board.AnswerResult{OK: true, Outcome: "away_started"}
}
