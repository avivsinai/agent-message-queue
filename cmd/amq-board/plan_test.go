package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/plan"
	"github.com/avivsinai/agent-message-queue/internal/planstore"
)

func TestSyncPlanStoresWorldAndComputedPlan(t *testing.T) {
	run, _ := watchFixture(t)
	state, err := run.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	run.syncPlan(t.Context(), state, run.loader.ReloadConfig().Board)
	run.stopPlans()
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
	run.stopPlans()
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

func TestSyncPlanHotReloadsDispatchPlanAndKeepsLastGood(t *testing.T) {
	t.Run("no good value yet writes no plan", func(t *testing.T) {
		run, loader := watchFixture(t)
		run.watch = false
		state, err := run.store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		rcPath := filepath.Join(filepath.Dir(run.store.BaseRoot), ".amqrc")
		if err := os.WriteFile(rcPath, []byte(`{"root":".agent-mail","dispatch":{"plan":"auto"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		var logs []string
		loader.Logf = func(format string, args ...any) {
			logs = append(logs, format)
		}
		cfg := loader.ReloadConfig().Board
		run.syncPlan(t.Context(), state, cfg)
		run.syncPlan(t.Context(), state, cfg)
		if _, _, err := planstore.Read(run.store.BaseRoot, time.Now()); !errors.Is(err, planstore.ErrNoPlan) {
			t.Fatalf("refused config with no prior good value should write no plan, got err = %v", err)
		}
		if len(logs) != 1 || !strings.Contains(logs[0], "writing no plan") {
			t.Fatalf("expected 1 refusal log line, got %q", logs)
		}
	})

	t.Run("advise to off to refused retains last good", func(t *testing.T) {
		run, loader := watchFixture(t)
		run.watch = false
		state, err := run.store.ReadContext(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		cfg := loader.ReloadConfig().Board
		rcPath := filepath.Join(filepath.Dir(run.store.BaseRoot), ".amqrc")
		var logs []string
		loader.Logf = func(format string, args ...any) {
			logs = append(logs, format)
		}

		steps := []struct {
			name     string
			content  string
			passes   int
			wantPlan bool
			wantLogs int
		}{
			{
				name:     "advise writes plan",
				content:  `{"root":".agent-mail","dispatch":{"plan":"advise"}}`,
				passes:   1,
				wantPlan: true,
				wantLogs: 0,
			},
			{
				name:     "follow writes plan",
				content:  `{"root":".agent-mail","dispatch":{"plan":"follow"}}`,
				passes:   1,
				wantPlan: true,
				wantLogs: 0,
			},
			{
				name:     "off removes plan without restart",
				content:  `{"root":".agent-mail","dispatch":{"plan":"off"}}`,
				passes:   1,
				wantPlan: false,
				wantLogs: 0,
			},
			{
				name:     "refused edit logs once and keeps off",
				content:  `{"root":".agent-mail","dispatch":{"plan":"auto"}}`,
				passes:   2,
				wantPlan: false,
				wantLogs: 1,
			},
			{
				name:     "restoring advise writes plan again",
				content:  `{"root":".agent-mail","dispatch":{"plan":"advise"}}`,
				passes:   1,
				wantPlan: true,
				wantLogs: 1,
			},
		}
		for _, step := range steps {
			if err := os.WriteFile(rcPath, []byte(step.content), 0o600); err != nil {
				t.Fatal(err)
			}
			for range step.passes {
				run.syncPlan(t.Context(), state, cfg)
			}
			_, _, err := planstore.Read(run.store.BaseRoot, time.Now())
			if step.wantPlan && err != nil {
				t.Fatalf("%s: want stored plan, got err = %v", step.name, err)
			}
			if !step.wantPlan && !errors.Is(err, planstore.ErrNoPlan) {
				t.Fatalf("%s: want ErrNoPlan, got err = %v", step.name, err)
			}
			if len(logs) != step.wantLogs {
				t.Fatalf("%s: log count = %d, want %d (%q)", step.name, len(logs), step.wantLogs, logs)
			}
		}
	})
}
