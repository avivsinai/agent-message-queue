package main

import (
	"errors"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

// publishWIPFacts gives amq dispatch the facts for its work limits. It reads
// the project setting on every pass and does nothing while it is not set.
func publishWIPFacts(store board.Store, state board.Snapshot, cfg board.Config, now time.Time) error {
	rc, err := (route.Walker{}).FindAmqrcForRoot(store.BaseRoot)
	if errors.Is(err, route.ErrAmqrcNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	profile, err := boardcontract.ParseWIPProfile(rc.DispatchWIPProfile())
	if err != nil || profile == nil {
		return err
	}
	return store.PublishWIPFacts(state, cfg, now)
}
