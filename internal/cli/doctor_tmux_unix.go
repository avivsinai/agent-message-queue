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

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// checkTmuxNotices reads, inside tmux and with list-clients and show-options
// only, the terminals that show this pane, allow-passthrough as it applies to
// this pane and the server's focus-events. It changes nothing.
func checkTmuxNotices(root string, mailboxes []fsq.MailboxInspection) (doctorCheck, bool) {
	pane := strings.TrimSpace(os.Getenv("TMUX_PANE"))
	if strings.TrimSpace(os.Getenv("TMUX")) == "" || !validTmuxPaneID(pane) {
		return doctorCheck{}, false
	}
	unreadable := func(err error) (doctorCheck, bool) {
		return doctorCheck{Name: "tmux", Status: "warn", Message: "could not read the tmux options for this pane: " + tmuxErrorText(err)}, true
	}
	passthrough, err := readTmuxOption("-pAv", "-t", pane, "allow-passthrough")
	// Only a tmux before 3.3 answers "invalid option"; a pane that is gone does not.
	if err != nil && strings.HasPrefix(tmuxErrorText(err), "invalid option") {
		passthrough = "not available"
	} else if err != nil {
		return unreadable(err)
	}
	focusEvents, err := readTmuxOption("-sv", "focus-events")
	if err != nil {
		return unreadable(err)
	}
	// Passthrough helps only iTerm2 and Ghostty; other terminals get the title and bell.
	terminals, _ := tmuxPaneTerminals(os.Getenv)
	titleOnly := len(terminals) > 0 && !slices.ContainsFunc(terminals, tmuxOuterShowsOSC9)
	var warnings []string
	if passthrough != "all" && !titleOnly {
		warnings = append(warnings, fmt.Sprintf("allow-passthrough is %s in this pane: for a wake notice in iTerm2 or Ghostty set it to all (tmux 3.4 or later); with on, or before tmux 3.3, tmux passes a notice only from a visible pane, and with off it passes none", passthrough))
	}
	guarded := func(m fsq.MailboxInspection) bool {
		return !strings.HasPrefix(startupInputGuard(root, m.Handle), inputGuardOff)
	}
	if focusEvents == "on" && slices.ContainsFunc(mailboxes, guarded) {
		warnings = append(warnings, "focus-events is on and seats run with the input guard on: when a program in a pane turns focus reports on, the guard reads each report as typing and holds the doorbell for the release time (input_stale_for, at least 5m for a likely draft). Set focus-events off")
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
