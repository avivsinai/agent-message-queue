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

// ClearSessionRouting removes a caller's queue pin before tests resolve
// temporary roots. Each test that needs a session sets its own environment.
func ClearSessionRouting() {
	for _, name := range []string{"AM_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT", "AM_BASE_ROOT_ID", "AM_SESSION", "AMQ_GLOBAL_ROOT"} {
		_ = os.Unsetenv(name)
	}
}
