package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

type planRequest struct {
	ctx   context.Context
	state board.Snapshot
	cfg   board.Config
}

// syncPlan keeps collection off the publication path. A watch retains one
// pending request; a newer publication replaces it, while planstore's
// generation check protects a write already in flight.
func (r *syncRun) syncPlan(ctx context.Context, state board.Snapshot, cfg board.Config) {
	if !r.watch {
		r.writePlanLogged(ctx, state, cfg)
		return
	}
	r.planMu.Lock()
	defer r.planMu.Unlock()
	if r.planStopped {
		return
	}
	if r.planRequests == nil {
		r.planRequests = make(chan planRequest, 1)
		r.planWG.Add(1)
		go r.collectPlans()
	}
	request := planRequest{ctx: ctx, state: state, cfg: cfg}
	select {
	case r.planRequests <- request:
	default:
		select {
		case <-r.planRequests:
		default:
		}
		r.planRequests <- request
	}
}

func (r *syncRun) collectPlans() {
	defer r.planWG.Done()
	for request := range r.planRequests {
		if request.ctx.Err() == nil {
			r.writePlanLogged(request.ctx, request.state, request.cfg)
		}
	}
}

func (r *syncRun) stopPlans() {
	r.planMu.Lock()
	if !r.planStopped {
		r.planStopped = true
		if r.planRequests != nil {
			close(r.planRequests)
		}
	}
	r.planMu.Unlock()
	r.planWG.Wait()
}

func (r *syncRun) writePlanLogged(ctx context.Context, state board.Snapshot, cfg board.Config) {
	if err := r.writePlan(ctx, state, cfg); err != nil {
		r.loader.Logf("amq-board sync: plan projection failed: %v", err)
	}
}

func (r *syncRun) resolvePlanMode() string {
	rc, err := (route.Walker{}).FindAmqrcForRoot(r.store.BaseRoot)
	if err != nil {
		if errors.Is(err, route.ErrAmqrcNotFound) {
			r.planMode = route.DispatchPlanAdvise
			r.planModeLoaded = true
			r.planModeWarning = ""
			return r.planMode
		}
		return r.keepPlanModeOnRefusal(err)
	}
	mode, err := rc.DispatchPlan()
	if err != nil {
		return r.keepPlanModeOnRefusal(err)
	}
	r.planMode = mode
	r.planModeLoaded = true
	r.planModeWarning = ""
	return r.planMode
}

func (r *syncRun) keepPlanModeOnRefusal(err error) string {
	msg := err.Error()
	if msg != r.planModeWarning {
		r.planModeWarning = msg
		if r.planModeLoaded {
			r.loader.Logf("amq-board sync: refused .amqrc dispatch.plan edit (keeping %q): %v", r.planMode, err)
		} else {
			r.loader.Logf("amq-board sync: refused .amqrc dispatch.plan (writing no plan): %v", err)
		}
	}
	if !r.planModeLoaded {
		return ""
	}
	return r.planMode
}

func (r *syncRun) writePlan(ctx context.Context, state board.Snapshot, cfg board.Config) error {
	switch r.resolvePlanMode() {
	case route.DispatchPlanOff:
		if err := planstore.Remove(r.store.BaseRoot); err != nil {
			return fmt.Errorf("remove plan: %w", err)
		}
		return nil
	case "":
		return nil
	}
	view, err := r.store.ReadHeldView(ctx, state)
	if err != nil {
		return fmt.Errorf("read publication: %w", err)
	}
	world, err := view.PlanWorld(cfg, r.store.Freshness())
	if err != nil {
		return fmt.Errorf("collect world: %w", err)
	}
	computed := plan.Compute(world)
	// Re-check mode before publishing so an in-flight async compute cannot write
	// plan.json after .amqrc switched to off or became invalid with no prior good value.
	switch r.resolvePlanMode() {
	case route.DispatchPlanOff:
		if err := planstore.Remove(r.store.BaseRoot); err != nil {
			return fmt.Errorf("remove plan: %w", err)
		}
		return nil
	case "":
		return nil
	}
	if err := planstore.Write(r.store.BaseRoot, world, computed); err != nil {
		return fmt.Errorf("write plan: %w", err)
	}
	return nil
}
