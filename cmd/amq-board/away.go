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
	reason := "away was not set"
	if request.Action == board.ActionReturnAway {
		reason = "return was not recorded; reload the board, then try again"
	}
	var input struct {
		StartedAt string `json:"started_at"`
		Until     string `json:"until"`
	}
	decoder := json.NewDecoder(bytes.NewBufferString(request.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return awayFailure(reason, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return awayFailure(reason, err)
	}
	start, startErr := time.Parse(time.RFC3339Nano, input.StartedAt)
	until, untilErr := time.Parse(time.RFC3339Nano, input.Until)
	if startErr != nil || untilErr != nil {
		return awayFailure(reason, errors.Join(startErr, untilErr))
	}
	if request.Action == board.ActionReturnAway {
		expected := board.AwayPeriod{StartedAt: start.UTC(), Until: until.UTC()}
		if err := store.ReturnAway(ctx, expected); err != nil {
			return awayFailure(reason, err)
		}
		return board.AnswerResult{OK: true, Outcome: "away_returned"}
	}
	if err := store.StartAway(ctx, start, until); err != nil {
		return awayFailure(reason, err)
	}
	return board.AnswerResult{OK: true, Outcome: "away_started"}
}
