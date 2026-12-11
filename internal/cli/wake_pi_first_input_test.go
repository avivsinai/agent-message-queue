//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
)

func TestWakePiFirstPasteWaitsForDelayedPrompt(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.harness = harness.Pi
	h.cfg.injectMode = wakeInjectModePaste
	h.cfg.retryUntil = wakeRetryUntilDrained
	h.cfg.settings = defaultWakeSettings()
	h.cfg.terminalTTY = "/dev/ttys-pi-test"
	calls := installDelayedPiTmux(t, h.cfg.terminalTTY)

	h.send("first", "")
	started := time.Now()
	h.scan(h.cfg)
	if elapsed := time.Since(started); elapsed < 1800*time.Millisecond {
		t.Fatalf("first paste happened after %s, before the two-second Pi prompt", elapsed)
	}
	if got := h.rings(); got != 1 {
		t.Fatalf("first doorbells = %d, want 1", got)
	}
	if got := readPiTmuxCalls(t, calls); got < 2 {
		t.Fatalf("pane reads = %d, want loading and ready reads", got)
	}

	h.drain()
	h.advance(3 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 0 {
		t.Fatalf("delivered first message needed a re-ring: %d", got)
	}
}

func installDelayedPiTmux(t *testing.T, tty string) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	if err := os.WriteFile(calls, []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
set -eu
case "$1" in
display-message)
  printf '%s\n' "$PI_TEST_TTY"
  ;;
capture-pane)
  n=$(cat "$PI_TEST_CALLS")
  n=$((n + 1))
  printf '%s\n' "$n" > "$PI_TEST_CALLS"
  if [ "$n" -lt 40 ]; then
    printf 'pi is loading\n'
  else
    printf '────────────────────\n\n────────────────────\n~/project\n0.0%%/200000(auto)  no-model\n'
  fi
  ;;
*)
  exit 2
  ;;
esac
`
	path := filepath.Join(dir, "tmux")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX", filepath.Join(dir, "tmux.sock")+",1,0")
	t.Setenv("TMUX_PANE", "%42")
	t.Setenv("PI_TEST_TTY", tty)
	t.Setenv("PI_TEST_CALLS", calls)
	return calls
}

func readPiTmuxCalls(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}
