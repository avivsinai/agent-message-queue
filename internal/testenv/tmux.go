// Package testenv isolates integration tests from the caller’s environment.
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
