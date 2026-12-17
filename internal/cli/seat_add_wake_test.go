//go:build darwin || linux

package cli

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestSeatAddWakeWaitDefaultsToSharedWait(t *testing.T) {
	if reflect.ValueOf(seatAddWakeWait).Pointer() != reflect.ValueOf(WaitSeatWakeReady).Pointer() {
		t.Fatal("seat add does not default to the shared wake wait")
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

func TestWaitSeatWakeReadyPastDeadlineDoesNotProbe(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	installHeldSeatClaudeHooks(t)
	setLiveTestWake(t, h, "held-add-generation")
	path := filepath.Join(fsq.AgentBase(h.root, h.cfg.me), wakeDialogFileName)
	if err := os.WriteFile(path, []byte(`{"schema":1,"event":"Startup","harness":"claude"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opened := time.Now().Add(-12 * time.Minute)
	if err := os.Chtimes(path, opened, opened); err != nil {
		t.Fatal(err)
	}
	ready, reason := WaitSeatWakeReady(context.Background(), h.root, h.cfg.me, time.Now().Add(-time.Second))
	if ready || !strings.Contains(reason, "context deadline exceeded") {
		t.Fatalf("past-deadline wake = %v %q", ready, reason)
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
