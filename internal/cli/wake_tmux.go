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

// tmuxPaneTerminals returns the terminal types of the clients whose session
// holds this pane, as tmux read them from each terminal's XTVERSION reply
// (client_termtype). These are the clients that tmux passes a notice from
// the pane to, also through a grouped session. A client whose terminal gave
// no type, such as a control-mode client, is left out.
func tmuxPaneTerminals(lookup func(string) string) ([]string, error) {
	pane := strings.TrimSpace(lookup("TMUX_PANE"))
	if strings.TrimSpace(lookup("TMUX")) == "" || !validTmuxPaneID(pane) {
		return nil, errors.New("tmux pane is not named")
	}
	ctx, cancel := context.WithTimeout(context.Background(), tmuxProbeTimeout)
	defer cancel()
	// Each line is one client: its type when its session has the pane, else empty.
	holdsPane := "#{W:#{P:#{?#{==:#{pane_id}," + pane + "},1,}}}"
	out, err := runTmuxCommand(ctx, "list-clients", "-F", "#{?"+holdsPane+",#{client_termtype},}")
	var types []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			types = append(types, line)
		}
	}
	return types, err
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
