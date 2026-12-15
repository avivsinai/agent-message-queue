// Package testenv isolates tests from the caller's environment.
package testenv

import (
	"os"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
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
	for _, name := range []string{sessionpin.EnvRoot, sessionpin.EnvRootID, sessionpin.EnvBaseRoot, sessionpin.EnvBaseRootID, sessionpin.EnvSession, "AMQ_GLOBAL_ROOT"} {
		_ = os.Unsetenv(name)
	}
	for _, name := range sessionguard.AgentSessionMarkers() {
		_ = os.Unsetenv(name)
	}
}
