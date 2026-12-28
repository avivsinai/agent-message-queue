//go:build darwin

package launch

import (
	"context"
	"os/exec"
	"strconv"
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
	out, err := NewGhosttyBackend().run(ctx, "app-running")
	if _, parseErr := strconv.ParseBool(out); err != nil || parseErr != nil {
		t.Fatalf("running check = %q, %v", out, err)
	}
}
