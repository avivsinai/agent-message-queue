//go:build darwin || linux

package cli

import (
	"testing"
	"time"
)

// waitForPiApprovalWakeExit joins the wake that the managed Pi command leaves
// to stop on its owner's exit before testing removes the mailbox. CI runs
// 49078188936 and 49080589970 failed TempDir cleanup while this write raced
// RemoveAll (gol6).
func waitForPiApprovalWakeExit(t *testing.T, sessionRoot string) {
	t.Helper()
	wake := inspectWakeLock(sessionRoot, "coder")
	if !wake.Exists || wake.Status == wakeLockStale {
		return
	}
	if !wake.IdentityConfirmed || wake.PID <= 0 || wake.Lock.Generation == "" {
		t.Fatalf("managed Pi wake has no confirmed identity: %+v", wake)
	}
	generation := wake.Lock.Generation
	deadline := time.Now().Add(wakeProcessExitTimeout)
	for {
		current := inspectWakeLock(sessionRoot, "coder")
		if !current.Exists || current.Status == wakeLockStale || current.Lock.Generation != generation {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("managed Pi wake %d generation %s did not exit within %s: %+v", wake.PID, generation, wakeProcessExitTimeout, current)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
