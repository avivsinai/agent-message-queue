package main

import (
	"context"
	"errors"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// serveSnapshot retains decoded facts while their generation holds. The
// model is never cached: time is an input of every projection.
type serveSnapshot struct {
	store      *board.Store
	generation uint64
	state      board.Snapshot
}

func serveBuilder(cache *serveSnapshot, now func() time.Time, logf func(string, ...any), stop func()) func(context.Context, board.FileConfig, bool) board.Model {
	return func(ctx context.Context, cfg board.FileConfig, _ bool) board.Model {
		state, err := cache.load(ctx)
		if err != nil {
			logf("snapshot not reloaded: %v", err)
			if errors.Is(err, board.ErrProjectChanged) {
				stop()
			}
		}
		model := state.Project(cfg.Board, now(), version)
		if err != nil {
			model.Sources = append(model.Sources, board.SourceView{Name: "board-state", Status: board.StatusDegraded, Partial: true, Detail: "Published snapshot could not be reloaded: " + err.Error()})
		}
		return model
	}
}

func (c *serveSnapshot) load(ctx context.Context) (board.Snapshot, error) {
	generation, err := c.store.PublishedGeneration(ctx)
	if err == nil && generation == c.generation {
		return c.state, nil
	}
	state, readErr := c.store.ReadContext(ctx)
	if readErr != nil {
		if err != nil {
			readErr = errors.Join(err, readErr)
		}
		return c.state, readErr
	}
	c.generation, c.state = state.Generation, state
	return state, nil
}
