package cli

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

const (
	tmuxProbeTimeout = 500 * time.Millisecond
	tmuxWaitDelay    = 100 * time.Millisecond
)

// runTmuxCommand runs one tmux command for the wake or doctor on the server
// named by $TMUX. The caller bounds it with ctx.
func runTmuxCommand(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "tmux", args...)
	cmd.WaitDelay = tmuxWaitDelay
	return cmd.Output()
}

func validTmuxPaneID(pane string) bool {
	return len(pane) >= 2 && pane[0] == '%' && strings.Trim(pane[1:], "0123456789") == ""
}

// tmuxOuterTerminalType returns the terminal type of the client that shows
// the wake's tmux session, as tmux read it from the terminal's XTVERSION
// reply (client_termtype). It is empty when the session has no client: tmux
// would then name a client of another session, and passthrough from this
// pane reaches no client.
func tmuxOuterTerminalType(lookup func(string) string) (string, error) {
	pane := strings.TrimSpace(lookup("TMUX_PANE"))
	if strings.TrimSpace(lookup("TMUX")) == "" || !validTmuxPaneID(pane) {
		return "", errors.New("tmux pane is not named")
	}
	ctx, cancel := context.WithTimeout(context.Background(), tmuxProbeTimeout)
	defer cancel()
	out, err := runTmuxCommand(ctx, "display-message", "-p", "-t", pane, "#{?session_attached,#{client_termtype},}")
	return strings.TrimSpace(string(out)), err
}

// tmuxOuterShowsOSC9 matches the XTVERSION replies of iTerm2
// ("iTerm2 <version>") and Ghostty ("ghostty <version>"), the prefixes tmux
// itself uses to detect them.
func tmuxOuterShowsOSC9(termType string) bool {
	return strings.HasPrefix(termType, "iTerm2 ") || strings.HasPrefix(termType, "ghostty ")
}

// tmuxPassthrough wraps seq for tmux to write to the outer terminal. Inside
// the wrapper tmux reads ESC ESC as one ESC; ESC \ ends it. tmux drops the
// wrapper unless the pane's allow-passthrough option permits it.
func tmuxPassthrough(seq string) string {
	return "\x1bPtmux;" + strings.ReplaceAll(seq, "\x1b", "\x1b\x1b") + "\x1b\\"
}
