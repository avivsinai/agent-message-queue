package main

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
)

func TestWritePlanStoresWorldAndComputedPlan(t *testing.T) {
	run, _ := watchFixture(t)
	state, err := run.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := run.writePlan(t.Context(), state, run.loader.ReloadConfig().Board); err != nil {
		t.Fatal(err)
	}
	world, computed, err := planstore.Read(run.store.BaseRoot, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	project, err := fsq.StableTreeIdentity(run.store.BaseRoot)
	if err != nil {
		t.Fatal(err)
	}
	if world.Project != project || computed.Project != project || world.Generation != state.Generation || computed.Generation != state.Generation {
		t.Fatalf("stored identity/generation = %+v %+v, state generation %d", world, computed, state.Generation)
	}
	if !computed.ComputedAt.Equal(world.Now) {
		t.Fatalf("plan time %s does not match world time %s", computed.ComputedAt, world.Now)
	}
}

func TestSyncPlanFailureLogsOnceAndLeavesLastGood(t *testing.T) {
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
	var lines []string
	loader.Logf = func(format string, args ...any) {
		lines = append(lines, format)
	}
	run.syncPlan(t.Context(), state, run.loader.ReloadConfig().Board)
	if len(lines) != 1 || !strings.Contains(lines[0], "plan projection failed") {
		t.Fatalf("log lines = %q", lines)
	}
	_, stored, err := planstore.Read(run.store.BaseRoot, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if stored.Generation != world.Generation {
		t.Fatalf("stored generation = %d, want last good %d", stored.Generation, world.Generation)
	}
}
