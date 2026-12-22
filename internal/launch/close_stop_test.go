package launch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type stopSeatPlanFunc func(ctx context.Context, targets []LayoutCloseTarget, checkState func() error) (string, string, error)

func (fn stopSeatPlanFunc) Apply(ctx context.Context, targets []LayoutCloseTarget, checkState func() error) (string, string, error) {
	return fn(ctx, targets, checkState)
}

func TestCloseLayoutStopPreflightAndApply(t *testing.T) {
	b, f := newFakeRexBackend(t)
	create := rexCreateRequest(t)
	created, err := b.Create(create)
	if err != nil {
		t.Fatal(err)
	}
	lease := mustAcquireLease(t, create.Root)
	if err := WriteBinding(create.Root, lease, created.Binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}

	tab := f.launched()
	planCalls := 0
	stopApplyCalls := 0
	req := LayoutCloseRequest{
		Root:       create.Root,
		Session:    create.Session,
		Generation: created.Binding.LaunchNonce,
		Stop:       true,
		Wait:       1500 * time.Millisecond,
		Backends:   map[string]Backend{LauncherRex: b},
		CheckRuntime: func(*fsq.DeliveryRoot, []LayoutCloseTarget) (string, string, error) {
			return "", "", nil
		},
		PlanStopSeats: func(sr StopSeatsRequest) (StopSeatPlan, string, string, error) {
			planCalls++
			for i := range sr.Targets {
				sr.Targets[i].StopState = "already_exited"
				if sr.DryRun {
					sr.Targets[i].WakeState = "would_retire"
				} else {
					sr.Targets[i].WakeState = "still_active"
				}
			}
			return stopSeatPlanFunc(func(ctx context.Context, targets []LayoutCloseTarget, checkState func() error) (string, string, error) {
				stopApplyCalls++
				for i := range targets {
					targets[i].WakeState = "retired"
				}
				return "", "", nil
			}), "", "", nil
		},
	}

	// Backend ownership/vacancy preflight must fail before StopSeatPlan.Apply mutates any wake.
	if got := CloseLayout(req); got.ExitCode != 6 || got.Binding != "retained" || planCalls != 1 || stopApplyCalls != 0 || len(tab.Panes) != 2 {
		t.Fatalf("occupied panes mutated wakes or closed: %+v planCalls=%d stopApplyCalls=%d panes=%d", got, planCalls, stopApplyCalls, len(tab.Panes))
	}

	for i := range tab.Panes {
		f.exitShell(&tab.Panes[i])
	}

	// Dry-run previews wake retirement, reports fractional wait_seconds faithfully, and leaves binding and panes untouched.
	planCalls = 0
	req.DryRun = true
	if got := CloseLayout(req); got.ExitCode != 0 || got.Outcome != "would_close" || !got.Stop || got.WaitSeconds != 1.5 || got.Binding != "retained" || planCalls != 1 || stopApplyCalls != 0 || got.Targets[0].WakeState != "would_retire" || got.Targets[0].StopState != "already_exited" || len(tab.Panes) != 2 {
		t.Fatalf("dry-run stop: %+v planCalls=%d stopApplyCalls=%d", got, planCalls, stopApplyCalls)
	}

	// Early preflight refusal leaves uninspected targets honestly unknown.
	req.DryRun = false
	req.PlanStopSeats = func(sr StopSeatsRequest) (StopSeatPlan, string, string, error) {
		sr.Targets[0].WakeState = "refused"
		return nil, sr.Targets[0].Handle, "wake_retire_unsupported", errors.New("raw wake")
	}
	if got := CloseLayout(req); got.ExitCode != 6 || got.Reason != "wake_retire_unsupported" || got.Targets[0].Outcome != "refused" || got.Targets[1].StopState != "unknown" || got.Targets[1].WakeState != "unknown" || len(tab.Panes) != 2 {
		t.Fatalf("early refusal target states: %+v", got)
	}

	// A timeout in StopSeatPlan.Apply retains binding and issues zero backend closes.
	req.PlanStopSeats = func(sr StopSeatsRequest) (StopSeatPlan, string, string, error) {
		sr.Targets[0].WakeState = "still_active"
		return stopSeatPlanFunc(func(ctx context.Context, targets []LayoutCloseTarget, checkState func() error) (string, string, error) {
			targets[0].WakeState = "still_active"
			return targets[0].Handle, "stop_timed_out", errors.New("stop deadline expired")
		}), "", "", nil
	}
	if got := CloseLayout(req); got.ExitCode != 6 || got.Reason != "stop_timed_out" || got.Binding != "retained" || got.Targets[0].Outcome != "refused" || got.Targets[0].WakeState != "still_active" || len(tab.Panes) != 2 {
		t.Fatalf("timeout stop: %+v panes=%d", got, len(tab.Panes))
	}

	// Shared stop deadline expiration after Apply returns must refuse before V1 backend.Close runs.
	req.Wait = 40 * time.Millisecond
	req.PlanStopSeats = func(sr StopSeatsRequest) (StopSeatPlan, string, string, error) {
		return stopSeatPlanFunc(func(ctx context.Context, targets []LayoutCloseTarget, checkState func() error) (string, string, error) {
			<-ctx.Done()
			for i := range targets {
				targets[i].WakeState = "retired"
			}
			return "", "", nil
		}), "", "", nil
	}
	if got := CloseLayout(req); got.ExitCode != 6 || got.Reason != "stop_timed_out" || got.Binding != "retained" || len(tab.Panes) != 2 {
		t.Fatalf("expired stopCtx before V1 close: %+v panes=%d", got, len(tab.Panes))
	}

	// Successful wake stop invokes PlanStopSeats once and proceeds to V1 vacant close and binding removal.
	planCalls = 0
	stopApplyCalls = 0
	req.Wait = 5 * time.Second
	req.PlanStopSeats = func(sr StopSeatsRequest) (StopSeatPlan, string, string, error) {
		planCalls++
		return stopSeatPlanFunc(func(ctx context.Context, targets []LayoutCloseTarget, checkState func() error) (string, string, error) {
			stopApplyCalls++
			for i := range targets {
				targets[i].WakeState = "retired"
			}
			return "", "", nil
		}), "", "", nil
	}
	if got := CloseLayout(req); got.ExitCode != 0 || got.Outcome != "closed" || got.Binding != "removed" || planCalls != 1 || stopApplyCalls != 1 || got.Targets[0].Outcome != "closed" || got.Targets[0].WakeState != "retired" || len(tab.Panes) != 0 {
		t.Fatalf("apply stop: %+v planCalls=%d stopApplyCalls=%d panes=%d", got, planCalls, stopApplyCalls, len(tab.Panes))
	}
	if _, err := LoadBinding(create.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("binding remained after close --stop: %v", err)
	}
	req.DryRun = true
	closed := CloseLayout(req)
	closedAt, err := time.Parse(time.RFC3339Nano, closed.ClosedAt)
	if err != nil || closedAt.IsZero() || closedAt.Location() != time.UTC || closed.Outcome != "already_closed" || closed.Binding != "absent" {
		t.Fatalf("dry-run close record = %+v, %v", closed, err)
	}
	dir, err := closeStateDir(create.Root)
	if err != nil {
		t.Fatal(err)
	}
	record, err := readLastClose(dir)
	_ = dir.Close()
	if err != nil || record.Generation != req.Generation || !record.ClosedAt.Equal(closedAt) {
		t.Fatalf("saved close record = %+v, %v", record, err)
	}
}

// Review finding on PR 2818: the preview before a stop refused the pane of the
// very seat that the plan was about to stop.
func TestCloseLayoutStopAcceptsOnlyPlannedPiPanes(t *testing.T) {
	b, f := newFakeRexBackend(t)
	create := rexCreateRequest(t)
	created, err := b.Create(create)
	if err != nil {
		t.Fatal(err)
	}
	lease := mustAcquireLease(t, create.Root)
	if err := WriteBinding(create.Root, lease, created.Binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	tab := f.launched()
	marked, applied, exits := 1, 0, false
	req := LayoutCloseRequest{
		Root: create.Root, Session: create.Session, Stop: true, Wait: 200 * time.Millisecond,
		Backends:     map[string]Backend{LauncherRex: b},
		CheckRuntime: func(*fsq.DeliveryRoot, []LayoutCloseTarget) (string, string, error) { return "", "", nil },
		PlanStopSeats: func(sr StopSeatsRequest) (StopSeatPlan, string, string, error) {
			for i := range sr.Targets[:marked] {
				sr.Targets[i].StopSeam, sr.Targets[i].StopState = StopSeamPiBridge, "still_running"
			}
			return stopSeatPlanFunc(func(_ context.Context, targets []LayoutCloseTarget, _ func() error) (string, string, error) {
				applied++
				for i := range targets {
					targets[i].StopState = "stopped"
				}
				for i := range tab.Panes {
					if exits {
						f.exitShell(&tab.Panes[i])
					}
				}
				return "", "", nil
			}), "", "", nil
		},
	}
	// One occupied pane is outside the plan: refuse before any seat stops.
	if got := CloseLayout(req); got.Reason != "seat_ownership_unverified" || applied != 0 || got.Targets[0].StopState != "still_running" || got.Targets[1].StopState != "still_running" || len(tab.Panes) != 2 {
		t.Fatalf("unplanned occupied pane: applied=%d %+v", applied, got)
	}
	// A pane that stays occupied after the stop keeps every terminal open.
	marked = 2
	if got := CloseLayout(req); got.Reason != "stop_timed_out" || applied != 1 || got.Binding != "retained" || len(tab.Panes) != 2 {
		t.Fatalf("pane still occupied after the stop: applied=%d %+v", applied, got)
	}
	exits, req.Wait = true, 4*time.Second
	if got := CloseLayout(req); got.Outcome != "closed" || applied != 2 || got.Binding != "removed" || len(tab.Panes) != 0 {
		t.Fatalf("planned stop: applied=%d %+v", applied, got)
	}
}

func newVacantRexCloseRequest(t *testing.T) LayoutCloseRequest {
	t.Helper()
	b, f := newFakeRexBackend(t)
	create := rexCreateRequest(t)
	created, err := b.Create(create)
	if err != nil {
		t.Fatal(err)
	}
	lease := mustAcquireLease(t, create.Root)
	if err := WriteBinding(create.Root, lease, created.Binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	for i := range f.launched().Panes {
		f.exitShell(&f.launched().Panes[i])
	}
	return LayoutCloseRequest{
		Root: create.Root, Session: create.Session, Generation: created.Binding.EffectiveGeneration(),
		Backends: map[string]Backend{LauncherRex: b},
		CheckRuntime: func(*fsq.DeliveryRoot, []LayoutCloseTarget) (string, string, error) {
			return "", "", nil
		},
	}
}

func TestCloseLayoutRefusesUnreadableCloseRecord(t *testing.T) {
	t.Run("record_write_precedes_binding_removal", func(t *testing.T) {
		req := newVacantRexCloseRequest(t)
		path := filepath.Join(req.Root.Base(), bindingDirectory, lastCloseFilename)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if got := CloseLayout(req); got.ExitCode != 6 || got.Reason != "close_record_write_failed" {
			t.Fatalf("close with unreadable record destination = %+v", got)
		}
		if _, err := LoadBinding(req.Root); err != nil {
			t.Fatalf("binding removed before the close record write: %v", err)
		}
	})
	t.Run("unreadable_record_is_not_legacy", func(t *testing.T) {
		req := newVacantRexCloseRequest(t)
		if got := CloseLayout(req); got.ExitCode != 0 || got.Outcome != "closed" {
			t.Fatalf("initial close = %+v", got)
		}
		path := filepath.Join(req.Root.Base(), bindingDirectory, lastCloseFilename)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		req.DryRun = true
		if got := CloseLayout(req); got.ExitCode != 6 || got.Reason != "close_record_unreadable" {
			t.Fatalf("unreadable close record = %+v", got)
		}
	})
}

func TestCloseLayoutStopRefusesLiveSeatsByProvider(t *testing.T) {
	if got := StopLiveSeatReason(ClaudeProvider); got != "stop_preconditions_unproven" {
		t.Fatalf("claude reason = %q", got)
	}
	if got := StopLiveSeatReason(PiProvider); got != "stop_preconditions_unproven" {
		t.Fatalf("pi reason = %q", got)
	}
	if got := StopLiveSeatReason(ACPProvider); got != "stop_unsupported_provider" {
		t.Fatalf("acp reason = %q", got)
	}
	if got := StopLiveSeatReason("unknown-harness"); got != "stop_unsupported_provider" {
		t.Fatalf("unknown reason = %q", got)
	}
}
