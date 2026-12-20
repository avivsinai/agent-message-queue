package main

import (
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// retroDocument is the complete machine-readable retro result shared by the
// CLI and the scheduler store.
type retroDocument struct {
	board.RetroView
	AskRoutes     []retroAskRouteSeat `json:"ask_routes"`
	AskRouteFacts retroAskRouteFacts  `json:"ask_route_facts"`
}

func buildRetroDocument(state board.Snapshot, cfg board.FileConfig, since string, reviews bool, now time.Time) (retroDocument, error) {
	period, _ := board.ParseDuration(since)
	view := state.Retro(now.Add(-period), now, cfg.Board)
	askRoutes := retroAskRoutes(state, view.Since, now)
	view.OwnerAudits = state.ProjectOwnerAudits()
	if reviews {
		report, err := state.RetroReviewReport(view.Since, now)
		if err != nil {
			return retroDocument{}, err
		}
		view.Reviews = &report
	}
	return retroDocument{RetroView: view, AskRoutes: askRoutes.routes, AskRouteFacts: askRoutes.facts}, nil
}
