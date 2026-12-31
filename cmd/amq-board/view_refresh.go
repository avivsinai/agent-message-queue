package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

const (
	viewRefreshWait = 2 * time.Second
	viewRefreshPoll = 25 * time.Millisecond
)

// refreshRequestedView gives an installed watch a short opportunity to answer
// the existing refresh request. It never performs a source acquisition itself.
func refreshRequestedView(ctx context.Context, store board.Store, cfg board.Config, state board.Snapshot, model board.Model, service serviceState, serviceErr, requestErr error) (board.Snapshot, board.Model) {
	previous := model
	timer := time.NewTimer(viewRefreshWait)
	defer timer.Stop()
	ticker := time.NewTicker(viewRefreshPoll)
	defer ticker.Stop()

poll:
	for {
		next, err := store.ReadView(ctx)
		if err == nil {
			err = next.EvidenceError()
		}
		if err == nil {
			candidate := next.ProjectSummary(cfg, time.Now().UTC(), version, store.Freshness())
			state, model = next, candidate
			advanced := next.Generation != previous.Generation || candidate.ConfirmedAt.After(previous.ConfirmedAt)
			if advanced && !candidate.Stale {
				return state, model
			}
		}
		if serviceErr == nil && (service.State == "missing" || !service.Running) {
			break
		}
		select {
		case <-ctx.Done():
			break poll
		case <-timer.C:
			break poll
		case <-ticker.C:
			continue
		}
	}
	if model.Stale {
		model.Refresh = staleViewRefresh(model, service, serviceErr, requestErr)
	}
	return state, model
}

func staleViewRefresh(model board.Model, service serviceState, serviceErr, requestErr error) *board.PublicationRefresh {
	if serviceErr == nil {
		switch {
		case service.State == "missing":
			return &board.PublicationRefresh{State: "service_not_installed", Reason: "the board service is not installed", Repair: "amq-board service install"}
		case !service.Running:
			return &board.PublicationRefresh{State: "service_stopped", Reason: "the board service is stopped", Repair: "amq-board service restart"}
		}
	}
	if reason := lastBoardPassFailure(model); reason != "" {
		return &board.PublicationRefresh{State: "last_pass_failed", Reason: "the last board pass failed: " + reason, Repair: "amq-board sync"}
	}
	if requestErr != nil {
		return &board.PublicationRefresh{State: "request_failed", Reason: "the board refresh request could not be written", Repair: "amq-board sync"}
	}
	if serviceErr != nil {
		return &board.PublicationRefresh{State: "service_unknown", Reason: "the board service state could not be read", Repair: "amq-board sync"}
	}
	return &board.PublicationRefresh{State: "refresh_pending", Reason: "the board service is running, but the requested pass has not published", Repair: "amq-board sync"}
}

func lastBoardPassFailure(model board.Model) string {
	for _, source := range model.Sources {
		if !source.ReadFailed {
			continue
		}
		detail := strings.Join(strings.Fields(source.Detail), " ")
		if detail == "" {
			detail = "source read failed"
		}
		runes := []rune(detail)
		if len(runes) > 160 {
			detail = string(runes[:160]) + "…"
		}
		return fmt.Sprintf("%s: %s", source.Name, detail)
	}
	return ""
}
