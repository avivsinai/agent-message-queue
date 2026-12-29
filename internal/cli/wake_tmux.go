package cli

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// tmuxProbeTimeout bounds each tmux query; tests that wait for an answer raise it.
var tmuxProbeTimeout = 500 * time.Millisecond

const tmuxWaitDelay = 100 * time.Millisecond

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

// tmuxPaneTerminals returns the XTVERSION types (client_termtype) of the
// clients whose session holds this pane, grouped sessions included: the
// clients tmux passes a notice to. A client with no type is left out.
func tmuxPaneTerminals(lookup func(string) string) ([]string, error) {
	pane := strings.TrimSpace(lookup("TMUX_PANE"))
	if strings.TrimSpace(lookup("TMUX")) == "" || !validTmuxPaneID(pane) {
		return nil, errors.New("tmux pane is not named")
	}
	ctx, cancel := context.WithTimeout(context.Background(), tmuxProbeTimeout)
	defer cancel()
	holdsPane := "#{W:#{P:#{?#{==:#{pane_id}," + pane + "},1,}}}"
	out, err := runTmuxCommand(ctx, "list-clients", "-F", "#{?"+holdsPane+",#{client_termtype},}")
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == '\n' }), err
}

// tmuxOuterShowsOSC9 matches the XTVERSION replies of iTerm2 and Ghostty by
// the prefixes tmux itself uses to detect them.
func tmuxOuterShowsOSC9(termType string) bool {
	return strings.HasPrefix(termType, "iTerm2 ") || strings.HasPrefix(termType, "ghostty ")
}

// tmuxPassthrough wraps seq for tmux to write to the outer terminal: tmux reads
// ESC ESC as one ESC, ESC \ ends it, and allow-passthrough must permit it.
func tmuxPassthrough(seq string) string {
	return "\x1bPtmux;" + strings.ReplaceAll(seq, "\x1b", "\x1b\x1b") + "\x1b\\"
}
