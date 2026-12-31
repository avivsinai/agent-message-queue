package main

import (
	"context"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
)

// syncPlan writes advice from one durable publication. It never acquires
// source facts and never makes the board publication fail.
func (r *syncRun) syncPlan(ctx context.Context, state board.Snapshot, cfg board.Config) {
	if err := r.writePlan(ctx, state, cfg); err != nil {
		r.loader.Logf("amq-board sync: plan projection failed: %v", err)
	}
}

func (r *syncRun) writePlan(ctx context.Context, state board.Snapshot, cfg board.Config) error {
	view, err := r.store.ReadHeldView(ctx, state)
	if err != nil {
		return fmt.Errorf("read publication: %w", err)
	}
	world, err := view.PlanWorld(cfg, r.store.Freshness())
	if err != nil {
		return fmt.Errorf("collect world: %w", err)
	}
	computed := plan.Compute(world)
	if err := planstore.Write(r.store.BaseRoot, world, computed); err != nil {
		return fmt.Errorf("write plan: %w", err)
	}
	return nil
}
