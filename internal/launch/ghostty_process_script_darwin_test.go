//go:build darwin

package launch

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// The running check and the version read go through the production runner to
// the process script. That script only reads the process list and the app
// bundle, so it sends no Apple event and cannot start Ghostty. Any state is
// fine: each step must reach the script and parse.
func TestGhosttyProcessScriptStepsRunThroughTheRunner(t *testing.T) {
	if _, err := exec.LookPath("osascript"); err != nil {
		t.Skip("osascript is missing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	backend := NewGhosttyBackend()
	out, err := backend.run(ctx, "app-running")
	if _, parseErr := strconv.ParseBool(out); err != nil || parseErr != nil {
		t.Fatalf("running check = %q, %v", out, err)
	}
	out, err = backend.run(ctx, "app-version")
	running, version, _ := strings.Cut(out, " ")
	_, parseErr := strconv.ParseBool(running)
	notInstalled := err != nil && strings.Contains(err.Error(), "Ghostty is not installed")
	if !notInstalled && (err != nil || parseErr != nil || !ghosttyVersionPattern.MatchString(version)) {
		t.Fatalf("version read = %q, %v", out, err)
	}
	// A running Ghostty's generation must name the kernel's start of the same
	// pid, or the hidden-process check could never match it.
	if running != "true" {
		return
	}
	generation, err := backend.run(ctx, "app-generation")
	pid, start, _ := strings.Cut(generation, ":")
	n, _ := strconv.Atoi(pid)
	if err != nil || !backend.savedGhosttyHidden(generation) {
		t.Fatalf("generation %q (start %s), kernel start %q, %v", generation, start, backend.processStart(n), err)
	}
}
