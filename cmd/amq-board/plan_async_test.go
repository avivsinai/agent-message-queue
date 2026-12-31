package main

import (
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
)

// Regression for agy's PR #3252 review: a real publication spent over 2s in syncPlan.
func TestSyncPlanWatchDoesNotWaitForCollection(t *testing.T) {
	run, loader := watchFixture(t)
	state, err := run.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	project, err := fsq.StableTreeIdentity(run.store.BaseRoot)
	if err != nil {
		t.Fatal(err)
	}
	world := plan.World{Project: project, Generation: state.Generation + 1, Now: time.Now().UTC()}
	if err := planstore.Write(run.store.BaseRoot, world, plan.Compute(world)); err != nil {
		t.Fatal(err)
	}
	cfg := loader.ReloadConfig().Board
	logging := make(chan struct{})
	release := make(chan struct{})
	var unblockOnce sync.Once
	unblock := func() { unblockOnce.Do(func() { close(release) }) }
	defer unblock()
	loader.Logf = func(string, ...any) {
		close(logging)
		<-release
	}
	returned := make(chan struct{})
	go func() {
		// The newer stored generation makes collection fail in the worker and
		// block in its logger. The publication caller must already have returned.
		run.syncPlan(t.Context(), state, cfg)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("watch syncPlan waited for collection")
	}
	select {
	case <-logging:
	case <-time.After(time.Second):
		t.Fatal("watch worker did not attempt collection")
	}
	unblock()
}
