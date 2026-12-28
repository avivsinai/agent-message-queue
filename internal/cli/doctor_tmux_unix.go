//go:build darwin || linux

package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
)

// checkTmuxNotices reads, inside tmux, the server options that decide how a
// wake reaches its terminal. It runs show-options only and changes nothing.
// Outside tmux, or when tmux does not answer, it has nothing to report.
func checkTmuxNotices(root string, handles []string) (doctorCheck, bool) {
	if strings.TrimSpace(os.Getenv("TMUX")) == "" {
		return doctorCheck{}, false
	}
	passthrough, err := readTmuxOption("-gwv", "allow-passthrough")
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
		warnings = append(warnings, "allow-passthrough is on: tmux passes a wake notice to the terminal only from a visible pane; set it to all")
	default:
		warnings = append(warnings, fmt.Sprintf("allow-passthrough is %s: tmux passes no wake notice to the terminal; set it to all", passthrough))
	}
	if focusEvents == "on" {
		var guarded []string
		for _, handle := range handles {
			if !strings.HasPrefix(startupInputGuard(root, handle), inputGuardOff) {
				guarded = append(guarded, handle)
			}
		}
		if len(guarded) > 0 {
			warnings = append(warnings, fmt.Sprintf("focus-events is on and the input guard is on for %s: the guard reads each focus change as typing and holds the doorbell up to input_stale_for; set focus-events off", strings.Join(guarded, ", ")))
		}
	}
	if len(warnings) > 0 {
		return doctorCheck{Name: "tmux", Status: "warn", Message: strings.Join(warnings, "; ")}, true
	}
	return doctorCheck{Name: "tmux", Status: "ok", Message: "allow-passthrough " + passthrough + ", focus-events " + focusEvents}, true
}

func readTmuxOption(flags, name string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxProbeTimeout)
	defer cancel()
	out, err := runTmuxCommand(ctx, "show-options", flags, name)
	return strings.TrimSpace(string(out)), err
}
