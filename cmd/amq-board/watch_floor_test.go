package main

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

type floorFakeRunner struct {
	calls [][]string
}

func (r *floorFakeRunner) WithInput(io.Reader) board.Runner { return r }

func (r *floorFakeRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	r.calls = append(r.calls, append([]string(nil), argv...))
	return nil, nil
}

func (r *floorFakeRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func publishFloorTestState(t *testing.T, run *syncRun) board.Snapshot {
	t.Helper()
	now := time.Now().UTC()
	state, err := run.store.CommitState(t.Context(), board.Acquisition{ProjectID: run.held.ProjectID, Input: board.Input{Now: now, Results: []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: run.session, Path: run.root}}}, Roster: []board.RosterEntry{{Session: run.session, Handle: "floor", ValidHandle: true}}}},
		{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: now}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.store.WriteFreshness(state, state.PublishedAt); err != nil {
		t.Fatal(err)
	}
	run.env.Now = func() time.Time { return state.PublishedAt.Add(time.Minute) }
	run.loader.Now = run.env.Now
	return state
}

// Review finding: an observer-only digest watch was rejected by roster validation
// before its EvaluateOnly floor pass.
func TestFloorStepWithoutRecipientsEvaluatesWithoutNotice(t *testing.T) {
	run, _ := watchFixture(t)
	cfg := board.DefaultFileConfig()
	cfg.Board.DailyDigest = "00:00"
	run.loader = &board.Live{Load: func() (board.FileConfig, []string) { return cfg, nil }, Logf: func(string, ...any) {}}
	state := publishFloorTestState(t, run)
	runner := &floorFakeRunner{}
	run.env.Run = runner
	floor := floorStep(run, "floor", nil, io.Discard)
	report, err := floor.report(t.Context(), state, nil, false, true)
	if err != nil || !report.Evaluated {
		t.Fatalf("observer-only floor evaluated = %t, report err = %v, err = %v", report.Evaluated, report.Err, err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("observer-only floor sent notices: %v", runner.calls)
	}
}

// Review finding: an observer-only watch evaluated the floor on every pass
// even when its daily digest was not configured or due.
func TestFloorStepSkipsObserverOnlyFloorWhenDigestIsNotDue(t *testing.T) {
	run, _ := watchFixture(t)
	state := publishFloorTestState(t, run)
	runner := &floorFakeRunner{}
	run.env.Run = runner
	floor := floorStep(run, "floor", nil, io.Discard)
	report, err := floor.report(t.Context(), state, nil, false, true)
	if err != nil || report.Evaluated {
		t.Fatalf("floor without a due digest evaluated = %t, report err = %v, err = %v", report.Evaluated, report.Err, err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("skipped floor called the runner: %v", runner.calls)
	}
}

func TestQuietFloorTicksUseHeldRoute(t *testing.T) {
	t.Parallel()
	run, _ := watchFixture(t)
	var routeCalls int
	run.env.Run = execRunner{amqExe: "/nonexistent-fixture", amqValidate: func(context.Context) error { routeCalls++; return nil }}
	floor := floorStep(run, "floor", []string{"lead"}, io.Discard)
	floor.pass(context.Background(), run.held, nil, false)
	if routeCalls != 0 {
		t.Fatalf("quiet floor revalidated the live AMQ route %d times", routeCalls)
	}
	floor.pass(context.Background(), run.held, nil, false)
	if routeCalls != 0 {
		t.Fatalf("second quiet floor started %d command validations", routeCalls)
	}
}

// A quiet floor's identity comes from the process's pinned session, not
// from another observable session in the same publication.
