// Package testenv isolates tests from the caller's environment.
package testenv

import (
	"os"
	"testing"
)

// LeaveCallerTmux removes the caller's tmux server from the environment for
// the rest of the test and restores it afterwards.
func LeaveCallerTmux(t testing.TB) {
	t.Helper()
	for _, name := range []string{"TMUX", "TMUX_PANE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// ClearSessionRouting removes a caller's queue pins and agent markers before
// tests resolve temporary roots. Each test that needs a session sets its own environment.
func ClearSessionRouting() {
	for _, name := range []string{"AM_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT", "AM_BASE_ROOT_ID", "AM_SESSION", "AMQ_GLOBAL_ROOT",
		"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CODEX_THREAD_ID", "AMQ_PI_SESSION_ID", "AMQ_MANAGED_SESSION"} {
		_ = os.Unsetenv(name)
	}
}
