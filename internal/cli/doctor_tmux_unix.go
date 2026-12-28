//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// checkTmuxNotices reads, inside tmux, what decides how a wake reaches its
// terminal: the terminals that show this pane, allow-passthrough as it
// applies to this pane (its own value, else its window's, else the global
// one) and the server's focus-events. It runs list-clients and show-options
// only and changes nothing. Outside tmux it has nothing to report.
func checkTmuxNotices(root string, handles []string) (doctorCheck, bool) {
	pane := strings.TrimSpace(os.Getenv("TMUX_PANE"))
	if strings.TrimSpace(os.Getenv("TMUX")) == "" || !validTmuxPaneID(pane) {
		return doctorCheck{}, false
	}
	unreadable := func(err error) (doctorCheck, bool) {
		return doctorCheck{Name: "tmux", Status: "warn", Message: "could not read the tmux options for this pane: " + tmuxErrorText(err)}, true
	}
	passthrough, err := readTmuxOption("-pAv", "-t", pane, "allow-passthrough")
	// A tmux before 3.3 has no such option; any other error, such as a pane
	// that is gone, leaves the value unknown.
	missing := err != nil && strings.HasPrefix(tmuxErrorText(err), "invalid option")
	if err != nil && !missing {
		return unreadable(err)
	}
	focusEvents, err := readTmuxOption("-sv", "focus-events")
	if err != nil {
		return unreadable(err)
	}
	// The wake sends a notice only to iTerm2 and Ghostty; any other named
	// terminal gets the title and bell, so passthrough does not matter there.
	terminals, _ := tmuxPaneTerminals(os.Getenv)
	osc9 := slices.ContainsFunc(terminals, tmuxOuterShowsOSC9)
	titleOnly := !osc9 && len(terminals) > 0
	forTerminal := ""
	if !osc9 {
		forTerminal = " for a notice in iTerm2 or Ghostty"
	}
	var warnings []string
	switch {
	case titleOnly:
	case missing:
		warnings = append(warnings, "this tmux has no allow-passthrough option (added in tmux 3.3): it passes a wake notice only from a visible pane; a hidden pane needs tmux 3.4 or later with all"+forTerminal)
	case passthrough == "on":
		warnings = append(warnings, "allow-passthrough is on in this pane: tmux passes a wake notice only from a visible pane; a hidden pane needs all"+forTerminal+" (tmux 3.4 or later)")
	case passthrough != "all":
		warnings = append(warnings, fmt.Sprintf("allow-passthrough is %s in this pane: tmux passes no wake notice; set it to all%s (tmux 3.4 or later; tmux 3.3 has only on, for a visible pane)", passthrough, forTerminal))
	}
	guarded := func(handle string) bool { return !strings.HasPrefix(startupInputGuard(root, handle), inputGuardOff) }
	if focusEvents == "on" && slices.ContainsFunc(handles, guarded) {
		warnings = append(warnings, "focus-events is on and seats run with the input guard on: when a program in a pane turns focus reports on, the guard reads each report as typing and holds the doorbell up to input_stale_for; set focus-events off")
	}
	if len(warnings) > 0 {
		return doctorCheck{Name: "tmux", Status: "warn", Message: strings.Join(warnings, "; ")}, true
	}
	if titleOnly {
		return doctorCheck{Name: "tmux", Status: "ok", Message: "the attached terminal gets the title and bell only, focus-events " + focusEvents}, true
	}
	return doctorCheck{Name: "tmux", Status: "ok", Message: "allow-passthrough all in this pane, focus-events " + focusEvents}, true
}

func readTmuxOption(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxProbeTimeout)
	defer cancel()
	out, err := runTmuxCommand(ctx, append([]string{"show-options"}, args...)...)
	return strings.TrimSpace(string(out)), err
}

// tmuxErrorText is the message tmux printed for a failed command, else err.
func tmuxErrorText(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) && strings.TrimSpace(string(exit.Stderr)) != "" {
		return strings.TrimSpace(string(exit.Stderr))
	}
	return err.Error()
}
