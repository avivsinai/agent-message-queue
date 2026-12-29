//go:build darwin || linux

package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestWaitResumeWakeBatchDoesNotProbeAtPastDeadline(t *testing.T) {
	targets := []resumeSeatTarget{
		{Session: 0, Root: "/one", Handle: "a", Result: launch.AgentReconcileResult{}},
		{Session: 1, Root: "/two", Handle: "b", Result: launch.AgentReconcileResult{}},
		{Session: 1, Root: "/two", Handle: "c", Result: launch.AgentReconcileResult{}},
	}
	calls := 0
	rows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(-time.Second), func(_ context.Context, _, _ string, _ time.Time) (bool, string) {
		calls++
		return false, "wake is not live"
	})
	if calls != 0 {
		t.Fatalf("readiness calls = %d, want no probes at an expired deadline", calls)
	}
	for _, row := range rows {
		if row.Status != "failed" || row.Reason != context.DeadlineExceeded.Error() {
			t.Fatalf("row = %+v, want deadline failure", row)
		}
	}
}

func TestWaitResumeWakeBatchDoesNotStartProbesAfterExpiry(t *testing.T) {
	targets := []resumeSeatTarget{
		{Root: "/one", Handle: "slow", Result: launch.AgentReconcileResult{}},
		{Root: "/one", Handle: "later-a", Result: launch.AgentReconcileResult{}},
		{Root: "/two", Handle: "later-b", Result: launch.AgentReconcileResult{}},
	}
	var calls []string
	rows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(10*time.Millisecond), func(_ context.Context, _, handle string, _ time.Time) (bool, string) {
		calls = append(calls, handle)
		time.Sleep(30 * time.Millisecond)
		return false, "slow wake"
	})
	if len(calls) != 1 || calls[0] != "slow" {
		t.Fatalf("readiness calls = %v, want only the pre-deadline probe", calls)
	}
	for i, row := range rows {
		if row.Status != "failed" {
			t.Fatalf("rows = %+v, want all failed", rows)
		}
		if i == 0 && row.Reason != "slow wake" || i > 0 && row.Reason != context.DeadlineExceeded.Error() {
			t.Fatalf("rows = %+v, want slow reason then deadline reasons", rows)
		}
	}
}

func TestWaitResumeWakeBatchExpiredSeatUsesDeadlineReason(t *testing.T) {
	targets := []resumeSeatTarget{
		{Root: "/one", Handle: "slow", Result: launch.AgentReconcileResult{Reason: "recovered"}},
		{Root: "/one", Handle: "later", Result: launch.AgentReconcileResult{Reason: "recovered"}},
	}
	rows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(10*time.Millisecond), func(_ context.Context, _, _ string, _ time.Time) (bool, string) {
		time.Sleep(30 * time.Millisecond)
		return false, "wake is not live"
	})
	if len(rows) != 2 || rows[1].Reason != "recovered: "+context.DeadlineExceeded.Error() {
		t.Fatalf("expired recovered seat rows = %+v", rows)
	}
}

func TestWaitResumeWakeBatchRejectsLateReady(t *testing.T) {
	targets := []resumeSeatTarget{{Root: "/one", Handle: "slow", Result: launch.AgentReconcileResult{}}}
	rows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(5*time.Millisecond), func(_ context.Context, _, _ string, _ time.Time) (bool, string) {
		time.Sleep(30 * time.Millisecond)
		return true, ""
	})
	if len(rows) != 1 || rows[0].Status != "failed" {
		t.Fatalf("late-ready rows = %+v, want failed", rows)
	}
}

func TestWaitResumeWakeBatchPreservesReasonWhenPollStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	targets := []resumeSeatTarget{{Root: "/one", Handle: "first", Result: launch.AgentReconcileResult{}}}
	rows := waitResumeWakeBatch(ctx, targets, time.Now().Add(time.Second), func(_ context.Context, _, _ string, _ time.Time) (bool, string) {
		return false, "wake is not live"
	})
	if len(rows) != 1 || rows[0].Status != "failed" || rows[0].Reason != "wake is not live" {
		t.Fatalf("stopped-poll rows = %+v, want the probe reason", rows)
	}
}

func TestWaitResumeWakeBatchPreservesLaunchFailure(t *testing.T) {
	targets := []resumeSeatTarget{
		{Root: "/one", Handle: "bad", Result: launch.AgentReconcileResult{Code: 6, Reason: "codex cannot resume in place"}},
		{Root: "/one", Handle: "good", Result: launch.AgentReconcileResult{}},
	}
	rows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(time.Second), func(_ context.Context, _, handle string, _ time.Time) (bool, string) {
		return handle == "good", "wake is not live"
	})
	if rows[0].Status != "failed" || !strings.Contains(rows[0].Reason, "codex cannot resume") || rows[1].Status != "ready" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestResumeReconcileOutcome(t *testing.T) {
	for _, tc := range []struct {
		name       string
		result     launch.ReconcileResult
		wantStatus string
		wantReason string
		wantRemedy string
		wantSeats  []string
	}{
		{name: "attached", result: launch.ReconcileResult{Outcome: launch.OutcomeAttached, Agents: []launch.AgentReconcileResult{{Handle: "first"}}}, wantStatus: "action_required", wantReason: "seat_recovery_unavailable", wantSeats: []string{"failed"}},
		{name: "partial", result: launch.ReconcileResult{Outcome: launch.OutcomeActionRequired, AggregateCode: 6, Reason: "inspect_unknown", Agents: []launch.AgentReconcileResult{
			{Handle: "first", RecoveredPane: "new-pane", ConversationDisposition: launch.DispositionResumed},
			{Handle: "second", Code: 6, ConversationDisposition: launch.DispositionActionRequired, Reason: "inspect_unknown"},
			{Handle: "third", ConversationDisposition: launch.DispositionNotAttempted},
		}}, wantStatus: "action_required", wantReason: "inspect_unknown", wantSeats: []string{"ready", "failed", "not_attempted"}},
		{name: "launcher refusal", result: launch.ReconcileResult{Outcome: launch.OutcomeActionRequired, AggregateCode: 6, Reason: "launcher_not_available", Evidence: "tmux: tmux binary missing", Remedy: "Correct the reason shown for tmux and run the command again."}, wantStatus: "action_required", wantReason: "launcher_not_available", wantRemedy: "tmux: tmux binary missing. Correct the reason shown for tmux and run the command again."},
		{name: "recovered", result: launch.ReconcileResult{Outcome: launch.OutcomeRecovered, Agents: []launch.AgentReconcileResult{{Handle: "first", ConversationDisposition: launch.DispositionResumed}}}, wantStatus: "started", wantReason: launch.RebootReasonPresentLayoutSeatRecovery, wantSeats: []string{"ready"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, targets := resumeReconcileOutcome(launch.RebootState{Status: "eligible", Reason: launch.RebootReasonPresentLayoutSeatRecovery}, "/one", true, false, tc.result)
			rows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(time.Second), func(_ context.Context, _, _ string, _ time.Time) (bool, string) { return true, "" })
			if state.Status != tc.wantStatus || state.Reason != tc.wantReason {
				t.Fatalf("state = %+v, want %s/%s", state, tc.wantStatus, tc.wantReason)
			}
			if tc.wantRemedy != "" && state.Remedy != tc.wantRemedy {
				t.Fatalf("remedy = %q, want %q", state.Remedy, tc.wantRemedy)
			}
			if len(rows) != len(tc.wantSeats) {
				t.Fatalf("rows = %+v", rows)
			}
			for i, want := range tc.wantSeats {
				if rows[i].Status != want {
					t.Fatalf("rows = %+v, want %v", rows, tc.wantSeats)
				}
			}
		})
	}
}

func TestMergeResumeSeatRowsMakesSessionActionRequired(t *testing.T) {
	rows := []resumeRow{
		{RebootState: launch.RebootState{Status: "started"}, Seats: []resumeSeatRow{{Handle: "ready", Status: "ready"}}},
		{RebootState: launch.RebootState{Status: "started"}, Seats: []resumeSeatRow{{Handle: "bad", Status: "failed", Reason: "wake is not live"}, {Handle: "later", Status: "not_attempted"}}},
	}
	if resumeSessionsFailed(rows) {
		t.Fatal("ready rows failed the batch before merging")
	}
	mergeResumeSeatRows(rows)
	if !resumeSessionsFailed(rows) {
		t.Fatal("failed seat did not fail the batch")
	}
	if rows[0].Status != "started" || rows[1].Status != "action_required" || rows[1].Reason != "seat_not_ready" || !strings.Contains(rows[1].Remedy, "failed (look at the pane)") {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestSeatWakeReadyRequiresLiveWake(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	ready, reason := seatWakeReadyContext(context.Background(), root, "claude", time.Now())
	if ready || !strings.Contains(reason, "wake is not live") {
		t.Fatalf("seatWakeReady() = (%t, %q), want dead wake", ready, reason)
	}
}

func TestWaitSeatWakeReadyRefusesPastDeadline(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	ready, reason := WaitSeatWakeReady(context.Background(), root, "claude", time.Now().Add(-time.Second))
	if ready || !strings.Contains(reason, "failed (look at the pane)") || !strings.Contains(reason, context.DeadlineExceeded.Error()) {
		t.Fatalf("WaitSeatWakeReady() = (%t, %q), want visible deadline failure", ready, reason)
	}
}

func TestWakeReadyRejectsStartupAndDeliveryHolds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker string
		want   string
	}{
		{name: "startup", marker: `{"schema":1,"event":"Startup","harness":"claude"}`, want: "has not reported that it started"},
		{name: "delivery", marker: `{"schema":1,"event":"PermissionRequest","harness":"claude","tool":"Bash"}`, want: "permission"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakeHoldHarness(t, wakeHoldPolicy{})
			installHeldSeatClaudeHooks(t)
			setLiveTestWake(t, h, "resume-ready-generation")
			path := filepath.Join(fsq.AgentBase(h.root, h.cfg.me), wakeDialogFileName)
			if err := os.WriteFile(path, []byte(tc.marker), 0o600); err != nil {
				t.Fatal(err)
			}
			opened := time.Now().Add(-12 * time.Minute)
			if err := os.Chtimes(path, opened, opened); err != nil {
				t.Fatal(err)
			}
			ready, reason := seatWakeReadyContext(context.Background(), h.root, h.cfg.me, time.Now())
			if ready || !strings.Contains(reason, tc.want) {
				t.Fatalf("seatWakeReady() = (%t, %q), want hold containing %q", ready, reason, tc.want)
			}
		})
	}
}
