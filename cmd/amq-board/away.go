package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func awayFailure(reason string, err error) board.AnswerResult {
	log.Printf("amq-board: %s: %v", reason, err)
	return board.AnswerResult{Reason: reason}
}

func submitAway(ctx context.Context, store board.Store, request board.AnswerRequest) board.AnswerResult {
	if request.Action == board.ActionReturnAway {
		if err := store.ReturnAway(ctx); err != nil {
			return awayFailure("return was not recorded", err)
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
		return awayFailure("away was not set", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return awayFailure("away was not set", err)
	}
	start, startErr := time.Parse(time.RFC3339Nano, input.StartedAt)
	until, untilErr := time.Parse(time.RFC3339Nano, input.Until)
	if startErr != nil || untilErr != nil {
		return awayFailure("away was not set", errors.Join(startErr, untilErr))
	}
	if err := store.StartAway(ctx, start, until); err != nil {
		return awayFailure("away was not set", err)
	}
	return board.AnswerResult{OK: true, Outcome: "away_started"}
}
