//go:build darwin || linux

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// installFakeTmux puts a tmux on PATH that answers from the FAKE_TMUX_*
// variables and appends each command line to the returned log. It models
// how tmux picks the client for a format: with no client in the pane's own
// session, #{client_termtype} names the client of another session.
func installFakeTmux(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "commands")
	script := `#!/bin/sh
case "$1" in warmup) exit 0;; esac
printf '%s\n' "$*" >> "$FAKE_TMUX_LOG"
[ -z "$FAKE_TMUX_HANG" ] || exec sleep 2
[ -z "$FAKE_TMUX_FAIL" ] || { echo "no server running" >&2; exit 1; }
for last; do :; done
case "$1 $last" in
"display-message #{client_termtype}") printf '%s\n' "${FAKE_TMUX_TERMTYPE:-$FAKE_TMUX_OTHER_SESSION_TERMTYPE}" ;;
"display-message #{?session_attached,#{client_termtype},}") printf '%s\n' "$FAKE_TMUX_TERMTYPE" ;;
"show-options allow-passthrough")
  value=$FAKE_TMUX_PASSTHROUGH
  case "$2 $3 $4" in *p*" -t $TMUX_PANE")
    [ -z "$FAKE_TMUX_PANE_GONE" ] || value=gone
    case "$2" in *A*) value=${FAKE_TMUX_PANE_PASSTHROUGH:-$value} ;; esac ;;
  esac
  case "$value" in
  gone) error="no such pane: $TMUX_PANE" ;;
  "") error="invalid option: allow-passthrough" ;;
  *) printf '%s\n' "$value"; exit 0 ;;
  esac
  case "$2" in *q*) exit 0 ;; esac
  echo "$error" >&2; exit 1
  ;;
"show-options focus-events") printf '%s\n' "$FAKE_TMUX_FOCUS_EVENTS" ;;
*) exit 1 ;;
esac
`
	path := filepath.Join(dir, "tmux")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(path, "warmup").Run(); err != nil {
		t.Fatalf("warm fake tmux: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX", filepath.Join(dir, "tmux.sock")+",1,0")
	t.Setenv("TMUX_PANE", "%42")
	t.Setenv("FAKE_TMUX_LOG", log)
	return log
}

func readFakeTmuxLog(t *testing.T, log string) []string {
	t.Helper()
	raw, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

const (
	tmuxTestAttentionFloor = "\x1b]0;AMQ attention\a\a"
	tmuxTestWrappedNotice  = "\x1bPtmux;\x1b\x1b]9;AMQ [s1]: new mail\a\x1b\\"
)

// emitTmuxTestAttention sends one notice through the wake's attention output
// inside tmux and returns the bytes and the recorded effects.
func emitTmuxTestAttention(t *testing.T) (string, []string) {
	t.Helper()
	t.Setenv("TERM_PROGRAM", "tmux")
	t.Setenv("VTE_VERSION", "")
	var written strings.Builder
	var recorded wakeAttentionEmission
	cfg := &wakeConfig{
		me:                    "codex",
		attentionIsTTY:        func() bool { return true },
		attentionIsForeground: func() bool { return false },
		attentionWrite:        func(data []byte) (int, error) { return written.Write(data) },
		recordAttention: func(emission wakeAttentionEmission) error {
			recorded = emission
			return nil
		},
	}
	payload := wakePayload{text: "AMQ [s1]: new mail", provenance: wakePayloadPeerHeaders}
	if err := emitWakeAttention(cfg, payload); err != nil {
		t.Fatal(err)
	}
	return written.String(), recorded.Effects
}

// Inside tmux, TERM_PROGRAM names tmux, so the wake asks tmux which terminal
// shows its session and sends OSC 9 through tmux passthrough only to a
// terminal that shows it.
func TestWakeAttentionInTmuxAsksTheAttachedTerminal(t *testing.T) {
	for _, row := range []struct {
		name, termType, otherSession string
		fail                         bool
		want                         string
	}{
		{"iTerm2", "iTerm2 3.7.11", "", false, tmuxTestAttentionFloor + tmuxTestWrappedNotice},
		{"Ghostty", "ghostty 1.2.3", "", false, tmuxTestAttentionFloor + tmuxTestWrappedNotice},
		{"other terminal", "WezTerm 20240203-110809-5046fc22", "", false, tmuxTestAttentionFloor},
		{"tmux error", "", "", true, tmuxTestAttentionFloor},
		// tmux passes the notice only to clients of the pane's own session.
		{"detached session, another session in iTerm2", "", "iTerm2 3.7.11", false, tmuxTestAttentionFloor},
	} {
		t.Run(row.name, func(t *testing.T) {
			log := installFakeTmux(t)
			t.Setenv("FAKE_TMUX_TERMTYPE", row.termType)
			t.Setenv("FAKE_TMUX_OTHER_SESSION_TERMTYPE", row.otherSession)
			if row.fail {
				t.Setenv("FAKE_TMUX_FAIL", "1")
			}
			written, effects := emitTmuxTestAttention(t)
			if written != row.want {
				t.Fatalf("attention = %q, want %q", written, row.want)
			}
			if got, want := slices.Contains(effects, wakeAttentionEffectOSC9), row.want != tmuxTestAttentionFloor; got != want {
				t.Fatalf("OSC 9 effect recorded = %v, want %v: %#v", got, want, effects)
			}
			if got := readFakeTmuxLog(t, log); !slices.Equal(got, []string{"display-message -p -t %42 #{?session_attached,#{client_termtype},}"}) {
				t.Fatalf("tmux commands = %q, want one query for the terminal of the wake's session", got)
			}
		})
	}
}

// The terminal query runs in the wake loop, so a hung tmux must not hold the
// notice.
func TestWakeAttentionBoundsHungTmux(t *testing.T) {
	log := installFakeTmux(t)
	t.Setenv("FAKE_TMUX_TERMTYPE", "iTerm2 3.7.11")
	t.Setenv("FAKE_TMUX_HANG", "1")
	started := time.Now()
	written, _ := emitTmuxTestAttention(t)
	if elapsed := time.Since(started); elapsed > 1500*time.Millisecond {
		t.Fatalf("hung tmux held the notice for %s", elapsed)
	}
	if written != tmuxTestAttentionFloor {
		t.Fatalf("attention after hung tmux = %q, want the title and bell only", written)
	}
	if got := readFakeTmuxLog(t, log); len(got) != 1 {
		t.Fatalf("tmux commands = %q, want the one terminal query", got)
	}
}
