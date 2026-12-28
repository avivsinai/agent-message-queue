//go:build darwin || linux

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// installFakeTmux puts a tmux on PATH that answers from the FAKE_TMUX_*
// variables and appends each command line to the returned log.
func installFakeTmux(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "commands")
	script := `#!/bin/sh
case "$1" in warmup) exit 0;; esac
printf '%s\n' "$*" >> "$FAKE_TMUX_LOG"
case "$1 $3" in
"display-message -t")
  [ -n "$FAKE_TMUX_TERMTYPE" ] || { echo "no server running" >&2; exit 1; }
  printf '%s\n' "$FAKE_TMUX_TERMTYPE"
  ;;
"show-options allow-passthrough") printf '%s\n' "$FAKE_TMUX_PASSTHROUGH" ;;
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

// Inside tmux, TERM_PROGRAM names tmux, so the wake asks tmux which terminal
// is attached and sends OSC 9 through tmux passthrough only to a terminal
// that shows it.
func TestWakeAttentionInTmuxAsksTheAttachedTerminal(t *testing.T) {
	const floor = "\x1b]0;AMQ attention\a\a"
	const wrapped = "\x1bPtmux;\x1b\x1b]9;AMQ [s1]: new mail\a\x1b\\"
	for _, row := range []struct {
		name, termType, want string
	}{
		{"iTerm2", "iTerm2 3.7.11", floor + wrapped},
		{"Ghostty", "ghostty 1.2.3", floor + wrapped},
		{"other terminal", "WezTerm 20240203-110809-5046fc22", floor},
		{"tmux error", "", floor},
	} {
		t.Run(row.name, func(t *testing.T) {
			log := installFakeTmux(t)
			t.Setenv("FAKE_TMUX_TERMTYPE", row.termType)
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
			if written.String() != row.want {
				t.Fatalf("attention = %q, want %q", written.String(), row.want)
			}
			if got, want := slices.Contains(recorded.Effects, wakeAttentionEffectOSC9), row.want != floor; got != want {
				t.Fatalf("OSC 9 effect recorded = %v, want %v: %#v", got, want, recorded.Effects)
			}
			if got := readFakeTmuxLog(t, log); !slices.Equal(got, []string{"display-message -p -t %42 #{client_termtype}"}) {
				t.Fatalf("tmux commands = %q, want one client_termtype query for the wake's pane", got)
			}
		})
	}
}
