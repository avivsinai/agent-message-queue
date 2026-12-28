package launch

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// itermTabScript asks a running iTerm for one new tab in the window that
// holds the caller's session. Every value arrives in argv and never in the
// script text. It checks that iTerm runs before it addresses iTerm, so it
// does not start iTerm, except when iTerm quits between the check and the tab.
const itermTabScript = `on run argv
	if application id "com.googlecode.iterm2" is not running then return "not-running"
	set callerID to item 1 of argv
	set cmd to ""
	repeat with i from 2 to count of argv
		set cmd to cmd & quoted form of (item i of argv) & " "
	end repeat
	tell application id "com.googlecode.iterm2"
		set winIDs to (get id of windows)
		repeat with i from 1 to (count of winIDs)
			set w to first window whose id is (item i of winIDs)
			repeat with t in tabs of w
				if (id of sessions of t) contains callerID then
					tell w to create tab with default profile command cmd
					return "requested"
				end if
			end repeat
		end repeat
	end tell
	return "no-window"
end run`

var itermTabArgPattern = regexp.MustCompile(`^[A-Za-z0-9/._-]+$`)

// runITermTabScript reports a timeout as context.DeadlineExceeded: iTerm may
// still have opened the tab.
func runITermTabScript(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "osascript", append([]string{"-e", itermTabScript}, args...)...).CombinedOutput()
	if ctx.Err() != nil {
		return string(out), ctx.Err()
	}
	return string(out), err
}

// requestITermTab asks iTerm once, without retries, for a tab that attaches
// the inspected session. Any doubt about the target keeps the printed command.
func (b *TmuxBackend) requestITermTab(ctx context.Context, binding BindingRecord, sessionID, printed string) string {
	argv, err := b.itermTabArgs(ctx, binding, sessionID)
	if err != nil {
		return "no iTerm tab, " + err.Error() + "; " + printed
	}
	tabCtx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	out, err := b.openITermTab(tabCtx, argv...)
	out = strings.TrimSpace(out)
	var reason string
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("iTerm did not answer within %s, so a tab may have opened (a first macOS Automation prompt waits for an answer); %s", backendCommandTimeout, printed)
	case err != nil && strings.Contains(out, "-1743"):
		reason = "macOS does not let this terminal control iTerm (Privacy & Security > Automation)"
	case err != nil:
		reason = fmt.Sprintf("osascript failed: %v: %s", err, out)
	case out == "requested":
		return "requested attach in a new iTerm tab: " + commandLine("", nil, argv[1:])
	case out == "not-running":
		reason = "iTerm is not running"
	case out == "no-window":
		reason = "no iTerm window holds this run's session"
	default:
		reason = fmt.Sprintf("osascript answered %q", out)
	}
	return "no iTerm tab, " + reason + "; " + printed
}

// itermTabArgs returns the caller's iTerm session and the attach command. The
// command names the inspected session ID on the server, socket and executable
// that Focus used, so a new session or server that reuses the name is never
// attached.
func (b *TmuxBackend) itermTabArgs(ctx context.Context, binding BindingRecord, sessionID string) ([]string, error) {
	_, caller, _ := strings.Cut(b.getenv("ITERM_SESSION_ID"), ":")
	if b.getenv("TERM_PROGRAM") != "iTerm.app" || !validUUID(caller) {
		return nil, errors.New("this run is not in an iTerm pane")
	}
	if !tmuxObjectID(sessionID, '$') {
		return nil, fmt.Errorf("tmux session ID %q is not exact", sessionID)
	}
	executable, err := exec.LookPath(b.binary)
	if err != nil || !filepath.IsAbs(executable) {
		return nil, fmt.Errorf("tmux executable %q has no absolute path", b.binary)
	}
	out, err := b.run(ctx, b.args("display-message", "-p", "-t", sessionID, tmuxFormat("session_id", "pid", "socket_path"))...)
	if err != nil {
		return nil, fmt.Errorf("tmux session %s cannot be checked: %w", sessionID, err)
	}
	epoch, socket := parseTmuxEpoch(binding), b.socketPath()
	got, want := strings.TrimSpace(out), strings.Join([]string{sessionID, epoch, socket}, tmuxFieldSeparator)
	// A session that ended after the inspection can still answer with exit 0
	// and an empty session ID.
	if id, _, _ := strings.Cut(got, tmuxFieldSeparator); id == "" {
		return nil, fmt.Errorf("tmux session %s is gone", sessionID)
	}
	if epoch == "" || got != want {
		return nil, fmt.Errorf("tmux reports session, server pid and socket %q, not %q", got, want)
	}
	for _, arg := range []string{executable, socket} {
		if !itermTabArgPattern.MatchString(arg) {
			return nil, fmt.Errorf("%q holds a byte that a tab command does not take", arg)
		}
	}
	return []string{caller, executable, "-S", socket, "attach-session", "-t", sessionID}, nil
}
