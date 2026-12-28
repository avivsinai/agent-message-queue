//go:build darwin

package launch

import (
	"context"
	"os/exec"
	"testing"
)

// The running check goes through the production runner to the process script.
// That script only reads the process list, so it sends no Apple event and
// cannot start Ghostty. Either answer is fine: the check must reach the script
// and parse.
func TestGhosttyRunningCheckRunsTheProcessScript(t *testing.T) {
	if _, err := exec.LookPath("osascript"); err != nil {
		t.Skip("osascript is missing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	if _, err := NewGhosttyBackend().ghosttyRunning(ctx); err != nil {
		t.Fatalf("running check: %v", err)
	}
}
