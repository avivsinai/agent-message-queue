//go:build darwin || linux

package cli

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
)

// checkTmuxNotices reads, inside tmux, the options that decide how a wake
// reaches its terminal: allow-passthrough as it applies to this pane (its own
// value, else its window's, else the global one) and the server's
// focus-events. It runs show-options only and changes nothing. Outside tmux,
// or when tmux does not answer, it has nothing to report.
func checkTmuxNotices(root string, handles []string) (doctorCheck, bool) {
	pane := strings.TrimSpace(os.Getenv("TMUX_PANE"))
	if strings.TrimSpace(os.Getenv("TMUX")) == "" || !validTmuxPaneID(pane) {
		return doctorCheck{}, false
	}
	// -q prints nothing for an option this tmux does not have.
	passthrough, err := readTmuxOption("-pqAv", "-t", pane, "allow-passthrough")
	if err != nil {
		return doctorCheck{}, false
	}
	focusEvents, err := readTmuxOption("-sv", "focus-events")
	if err != nil {
		return doctorCheck{}, false
	}
	var warnings []string
	switch passthrough {
	case "all":
	case "on":
		warnings = append(warnings, "allow-passthrough is on in this pane: tmux passes a wake notice only from a visible pane; a hidden pane needs all (tmux 3.4 or later)")
	case "":
		warnings = append(warnings, "this tmux has no allow-passthrough option (added in tmux 3.3): it passes a wake notice only from a visible pane; a hidden pane needs tmux 3.4 or later with all")
	default:
		warnings = append(warnings, fmt.Sprintf("allow-passthrough is %s in this pane: tmux passes no wake notice; set it to all (tmux 3.4 or later; tmux 3.3 has only on, for a visible pane)", passthrough))
	}
	guarded := func(handle string) bool { return !strings.HasPrefix(startupInputGuard(root, handle), inputGuardOff) }
	if focusEvents == "on" && slices.ContainsFunc(handles, guarded) {
		warnings = append(warnings, "focus-events is on and seats run with the input guard on: when a program in a pane turns focus reports on, the guard reads each report as typing and holds the doorbell up to input_stale_for; set focus-events off")
	}
	if len(warnings) > 0 {
		return doctorCheck{Name: "tmux", Status: "warn", Message: strings.Join(warnings, "; ")}, true
	}
	return doctorCheck{Name: "tmux", Status: "ok", Message: "allow-passthrough all in this pane, focus-events " + focusEvents}, true
}

func readTmuxOption(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxProbeTimeout)
	defer cancel()
	out, err := runTmuxCommand(ctx, append([]string{"show-options"}, args...)...)
	return strings.TrimSpace(string(out)), err
}
