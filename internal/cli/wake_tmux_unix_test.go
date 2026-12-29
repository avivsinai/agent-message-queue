//go:build darwin || linux

package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/creack/pty"
)

// installFakeTmux puts a tmux on PATH that answers from the FAKE_TMUX_*
// variables and appends each command line to the returned log. Each line of
// FAKE_TMUX_CLIENTS is one client: 1 when its session holds the pane, else 0,
// then its terminal type. list-clients prints, as the wake's format does, the
// type of a client that holds the pane and an empty line for any other.
func installFakeTmux(t *testing.T) string {
	t.Helper()
	setTmuxProbeTimeout(t, 5*time.Second)
	dir := t.TempDir()
	log := filepath.Join(dir, "commands")
	script := `#!/bin/sh
case "$1" in warmup) exit 0;; esac
printf '%s\n' "$*" >> "$FAKE_TMUX_LOG"
[ -z "$FAKE_TMUX_HANG" ] || exec sleep 2
[ -z "$FAKE_TMUX_FAIL" ] || { echo "no server running" >&2; exit 1; }
for last; do :; done
case "$1 $last" in
"list-clients "*)
  printf '%s\n' "$FAKE_TMUX_CLIENTS" | while read -r holds type; do
    if [ "$holds" = 1 ]; then printf '%s\n' "$type"; else echo; fi
  done
  ;;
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

// setTmuxProbeTimeout sets the limit of each tmux query for one test. Tests
// that wait for tmux's answer use 5 s, so a loaded machine cannot fail them.
func setTmuxProbeTimeout(t *testing.T, limit time.Duration) {
	t.Helper()
	old := tmuxProbeTimeout
	tmuxProbeTimeout = limit
	t.Cleanup(func() { tmuxProbeTimeout = old })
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

// tmuxTestClientsQuery is the one command the wake runs for pane %42.
const tmuxTestClientsQuery = "list-clients -F #{?#{W:#{P:#{?#{==:#{pane_id},%42},1,}}},#{client_termtype},}"

// Inside tmux, TERM_PROGRAM names tmux, so the wake asks tmux which terminals
// show the pane and sends OSC 9 through tmux passthrough when one of them
// shows it.
func TestWakeAttentionInTmuxAsksTheAttachedTerminal(t *testing.T) {
	for _, row := range []struct {
		name, clients string
		fail          bool
		want          string
	}{
		{"iTerm2", "1 iTerm2 3.7.11", false, tmuxTestAttentionFloor + tmuxTestWrappedNotice},
		{"Ghostty", "1 ghostty 1.2.3", false, tmuxTestAttentionFloor + tmuxTestWrappedNotice},
		{"other terminal", "1 WezTerm 20240203-110809-5046fc22", false, tmuxTestAttentionFloor},
		{"tmux error", "1 iTerm2 3.7.11", true, tmuxTestAttentionFloor},
		// tmux passes the notice only to clients whose session holds the pane.
		{"no client of the pane's session, another session in iTerm2", "0 iTerm2 3.7.11", false, tmuxTestAttentionFloor},
		// Every client counts, not only the most recently active one.
		{"a newer WezTerm client and an iTerm2 client", "1 WezTerm 20240203-110809-5046fc22\n1 iTerm2 3.7.11", false, tmuxTestAttentionFloor + tmuxTestWrappedNotice},
	} {
		t.Run(row.name, func(t *testing.T) {
			log := installFakeTmux(t)
			t.Setenv("FAKE_TMUX_CLIENTS", row.clients)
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
			if got := readFakeTmuxLog(t, log); !slices.Equal(got, []string{tmuxTestClientsQuery}) {
				t.Fatalf("tmux commands = %q, want one query for the terminals that show the pane", got)
			}
		})
	}
}

// The terminal query runs in the wake loop, so a hung tmux must not hold the
// notice.
func TestWakeAttentionBoundsHungTmux(t *testing.T) {
	production := tmuxProbeTimeout
	log := installFakeTmux(t)
	setTmuxProbeTimeout(t, production)
	t.Setenv("FAKE_TMUX_CLIENTS", "1 iTerm2 3.7.11")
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

// On a real tmux server the wake's session has no client of its own. Two
// sessions are grouped with it: one shows the group's other window in a
// terminal that names itself iTerm2, and one has a newer WezTerm client. An
// unrelated session shows a Ghostty client. tmux passes the notice to both
// group clients, so the wake sends it although the newest client is WezTerm
// and the iTerm2 client's current window is not the pane's.
func TestWakeAttentionInRealTmuxFindsTheTerminalOfAGroupedSession(t *testing.T) {
	testenv.LeaveCallerTmux(t)
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	setTmuxProbeTimeout(t, 5*time.Second)
	socket := fmt.Sprintf("amq-osc9-%d-%d", os.Getpid(), time.Now().UnixNano())
	tmux := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("tmux", append([]string{"-L", socket, "-f", "/dev/null"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %q: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// Each pane runs sleep, not an interactive shell: on kill-server a shell
	// writes its history into the test home while the test removes it.
	tmux("new-session", "-d", "-s", "wake", "-x", "80", "-y", "24", "sleep 60")
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })
	tmux("new-window", "-d", "-t", "wake", "sleep 60")
	tmux("new-session", "-d", "-t", "wake", "-s", "iterm")
	tmux("select-window", "-t", "iterm:1")
	tmux("new-session", "-d", "-t", "wake", "-s", "wezterm")
	tmux("new-session", "-d", "-s", "other", "-x", "80", "-y", "24", "sleep 60")
	for _, client := range [][2]string{{"other", "ghostty 1.2.3"}, {"iterm", "iTerm2 3.7.11"}, {"wezterm", "WezTerm 20240203-110809-5046fc22"}} {
		attachTestTerminal(t, socket, client[0], client[1])
		for deadline := time.Now().Add(3 * time.Second); !strings.Contains(tmux("list-clients", "-F", "#{client_termtype}"), client[1]); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the %s client never named its terminal", client[1])
			}
		}
	}
	t.Setenv("TMUX", tmux("display-message", "-p", "#{socket_path}")+",1,0")
	t.Setenv("TMUX_PANE", tmux("display-message", "-p", "-t", "wake:0", "#{pane_id}"))

	got, err := tmuxPaneTerminals(os.Getenv)
	slices.Sort(got)
	if want := []string{"WezTerm 20240203-110809-5046fc22", "iTerm2 3.7.11"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("terminals that show the pane = %q, %v; want %q", got, err, want)
	}
	if written, _ := emitTmuxTestAttention(t); written != tmuxTestAttentionFloor+tmuxTestWrappedNotice {
		t.Fatalf("attention = %q, want the notice wrapped for tmux", written)
	}
}

// attachTestTerminal attaches a tmux client to session on a pseudo-terminal
// that answers tmux's XTVERSION query as version and reads all other output.
func attachTestTerminal(t *testing.T, socket, session, version string) {
	t.Helper()
	cmd := exec.Command("tmux", "-L", socket, "attach", "-t", session)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = terminal.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	go func() {
		var seen []byte
		answered := false
		buf := make([]byte, 4096)
		for {
			n, err := terminal.Read(buf)
			if err != nil {
				return
			}
			if !answered {
				seen = append(seen, buf[:n]...)
				if answered = bytes.Contains(seen, []byte("\x1b[>q")); answered {
					_, _ = terminal.WriteString("\x1bP>|" + version + "\x1b\\")
				}
			}
		}
	}()
}
