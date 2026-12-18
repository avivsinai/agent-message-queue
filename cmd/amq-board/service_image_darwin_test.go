//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

// Regression: PR #2695 review (comment 7826075833), replacing the mapped path must not supply a different process version.
func TestRunningImageVersionRejectsReplacedMappedPath(t *testing.T) {
	dir := evalSymlinksFatal(t, t.TempDir())
	runningExe := filepath.Join(dir, "amq-board")
	pid := startVersionedImage(t, runningExe, "1.0.0")
	newExe := filepath.Join(dir, "new", "amq-board")
	buildVersionedImage(t, newExe, "1.1.0")
	if err := os.Rename(newExe, runningExe); err != nil {
		t.Fatal(err)
	}
	previous := loginservice.RunOutput
	t.Cleanup(func() { loginservice.RunOutput = previous })
	loginservice.RunOutput = func(string, ...string) (string, error) { return managerOutputForBoardPID(pid) }
	u := boardServiceUnit(strings.Repeat("a", 64))
	reason, fix, keepNotice := runningImageRemedy(u, runningExe, "board-watch", false, func() servicePublisher {
		t.Fatal("publisher evidence read after an unknown process image")
		return servicePublisher{}
	})
	if reason != "running binary unknown" || fix != "amq-board service restart" || keepNotice {
		t.Fatalf("replaced-path remedy = %q, %q, keep notice %t", reason, fix, keepNotice)
	}
}
