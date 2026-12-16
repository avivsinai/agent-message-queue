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

func TestWaitResumeWakeBatchUsesOneDeadline(t *testing.T) {
	targets := []resumeSeatTarget{
		{Session: 0, Root: "/one", Handle: "a", Result: launch.AgentReconcileResult{}},
		{Session: 1, Root: "/two", Handle: "b", Result: launch.AgentReconcileResult{}},
		{Session: 1, Root: "/two", Handle: "c", Result: launch.AgentReconcileResult{}},
	}
	calls := 0
	rows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(-time.Second), func(_, _ string, _ time.Time) (bool, string) {
		calls++
		return false, "wake is not live"
	})
	if calls != len(targets) {
		t.Fatalf("readiness calls = %d, want one per seat at the shared deadline", calls)
	}
	for _, row := range rows {
		if row.Status != "failed" || row.Reason != "wake is not live" {
			t.Fatalf("row = %+v, want failed wake", row)
		}
	}
}

func TestWaitResumeWakeBatchPreservesLaunchFailure(t *testing.T) {
	targets := []resumeSeatTarget{
		{Root: "/one", Handle: "bad", Result: launch.AgentReconcileResult{Code: 6, Reason: "codex cannot resume in place"}},
		{Root: "/one", Handle: "good", Result: launch.AgentReconcileResult{}},
	}
	rows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(time.Second), func(_, handle string, _ time.Time) (bool, string) {
		return handle == "good", "wake is not live"
	})
	if rows[0].Status != "failed" || !strings.Contains(rows[0].Reason, "codex cannot resume") || rows[1].Status != "ready" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestPartialRecoveryRowsAreReadyFailedAndNotAttempted(t *testing.T) {
	targets := []resumeSeatTarget{
		{Root: "/one", Handle: "first", Result: launch.AgentReconcileResult{RecoveredPane: "new-pane", ConversationDisposition: launch.DispositionResumed}},
		{Root: "/one", Handle: "second", Result: launch.AgentReconcileResult{Code: 6, ConversationDisposition: launch.DispositionActionRequired, Reason: "inspect_unknown"}},
		{Root: "/one", Handle: "third", Result: launch.AgentReconcileResult{ConversationDisposition: launch.DispositionNotAttempted}},
	}
	rows := waitResumeWakeBatch(context.Background(), targets, time.Now().Add(time.Second), func(_, _ string, _ time.Time) (bool, string) { return true, "" })
	if rows[0].Status != "ready" || rows[1].Status != "failed" || rows[2].Status != "not_attempted" {
		t.Fatalf("partial recovery rows = %+v", rows)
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
	ready, reason := seatWakeReady(root, "claude", time.Now())
	if ready || !strings.Contains(reason, "wake is not live") {
		t.Fatalf("seatWakeReady() = (%t, %q), want dead wake", ready, reason)
	}
}

func TestWaitSeatWakeReadyChecksOnceAtPastDeadline(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	ready, reason := WaitSeatWakeReady(context.Background(), root, "claude", time.Now().Add(-time.Second))
	if ready || !strings.Contains(reason, "failed (look at the pane)") || !strings.Contains(reason, "wake is not live") {
		t.Fatalf("WaitSeatWakeReady() = (%t, %q), want one visible dead-wake failure", ready, reason)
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
			ready, reason := seatWakeReady(h.root, h.cfg.me, time.Now())
			if ready || !strings.Contains(reason, tc.want) {
				t.Fatalf("seatWakeReady() = (%t, %q), want hold containing %q", ready, reason, tc.want)
			}
		})
	}
}
