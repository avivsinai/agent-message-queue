//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
)

func TestWakeCommandEnvKeepsPiTmuxProbeEnvironment(t *testing.T) {
	tty := "/dev/ttys-pi-test"
	calls := installStaticPiTmux(t, tty, "────────────────────\n\n────────────────────\n~/project\n0.0%/200000(auto)  model-id\n")
	t.Setenv("WAKE_TEST_SECRET", "do-not-inherit")
	child, err := wakeCommandEnv(os.Environ(), "/tmp/amq-root", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"PATH", "TMUX", "TMUX_PANE"} {
		value, ok := lookupEnv(child, key)
		if !ok {
			t.Fatalf("wake child dropped %s", key)
		}
		t.Setenv(key, value)
	}
	if _, ok := lookupEnv(child, "WAKE_TEST_SECRET"); ok {
		t.Fatal("wake child inherited an unrelated secret")
	}
	ready, err := readPiTmuxInputPrompt(tty)
	if err != nil || !ready {
		t.Fatalf("probe through wake child environment: ready=%v err=%v", ready, err)
	}
	if got := readPiTmuxCalls(t, calls); got != 1 {
		t.Fatalf("pane reads through wake child environment = %d, want 1", got)
	}
}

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

func TestWakePiNeverReadyFallsBackAndReRings(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.cfg.harness = harness.Pi
	h.cfg.injectMode = wakeInjectModePaste
	h.cfg.retryUntil = wakeRetryUntilDrained
	h.cfg.settings = defaultWakeSettings()
	h.cfg.terminalTTY = "/dev/ttys-pi-test"
	h.cfg.piInputWait = 20 * time.Millisecond
	h.cfg.piInputProbe = func() (bool, error) { return false, errors.New("pane read failed") }

	h.send("first", "")
	stderr := captureWakeStderr(t, func() { h.scan(h.cfg) })
	if got := h.rings(); got != 1 {
		t.Fatalf("fallback doorbells = %d, want 1", got)
	}
	if !strings.Contains(stderr, "pi input was not ready within 20ms; using terminal doorbell") {
		t.Fatalf("fallback diagnostic = %q", stderr)
	}
	h.advance(3 * time.Minute)
	h.scan(h.cfg)
	if got := h.rings(); got != 1 {
		t.Fatalf("never-ready re-rings = %d, want 1", got)
	}
	h.advance(3 * time.Minute)
	stderr += captureWakeStderr(t, func() { h.scan(h.cfg) })
	if got := h.rings(); got != 0 {
		t.Fatalf("re-rings after the single recovery = %d, want 0", got)
	}
	if got := strings.Count(stderr, "pi input was not ready within"); got != 1 {
		t.Fatalf("fallback diagnostics = %d, want one", got)
	}
}

func TestPiInputPromptVisible(t *testing.T) {
	ready := "────────────────────\n\n────────────────────\n~/project\n0.0%/200000(auto)  model-id\n"
	for _, test := range []struct {
		name string
		text string
		want bool
	}{
		{name: "editor and footer", text: ready, want: true},
		{name: "loading", text: "pi is loading\n"},
		{name: "one border", text: "────────────────────\n~/project\n0.0%/200000(auto)  model-id\n"},
		{name: "no footer", text: "────────────────────\n\n────────────────────\n~/project\n"},
		{name: "text beside borders", text: "loading ────────────────────\n\n────────────────────\n~/project\n0.0%/200000(auto)  model-id\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := piInputPromptVisible(test.text); got != test.want {
				t.Fatalf("piInputPromptVisible() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestPiNativeReadyReportReleasesInputWait(t *testing.T) {
	for _, test := range []struct {
		name  string
		live  wakePiBridgeLiveness
		ready bool
	}{
		{name: "model ready", live: wakePiBridgeLiveness{PID: os.Getpid(), Generation: "generation", Surface: "tui", Doorbell: true}, ready: true},
		{name: "model not ready", live: wakePiBridgeLiveness{PID: os.Getpid(), State: piBridgeLivenessNotReady}},
		{name: "process identity changed", live: wakePiBridgeLiveness{PID: os.Getpid(), ProcessStart: "different-process", Generation: "generation", Surface: "tui", Doorbell: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("TMUX", "")
			t.Setenv("TMUX_PANE", "")
			cfg := &wakeConfig{piBridgeLivenessRead: func(time.Time) (wakePiBridgeLiveness, bool) {
				return test.live, true
			}}
			ready, err := cfg.piInputPromptReady()
			if ready != test.ready {
				t.Fatalf("native report readiness = %v, want %v (err=%v)", ready, test.ready, err)
			}
			if test.ready && err != nil {
				t.Fatalf("ready native report: %v", err)
			}
		})
	}
}

func TestReadPiTmuxInputPromptChecksBoundTTY(t *testing.T) {
	tty := "/dev/ttys-pi-test"
	calls := installStaticPiTmux(t, tty, "────────────────────\n\n────────────────────\n~/project\n0.0%/200000(auto)  model-id\n")
	ready, err := readPiTmuxInputPrompt("/dev/ttys-other")
	if err == nil || ready {
		t.Fatalf("wrong pane TTY: ready=%v err=%v", ready, err)
	}
	if got := readPiTmuxCalls(t, calls); got != 0 {
		t.Fatalf("wrong TTY read pane text %d times", got)
	}
	ready, err = readPiTmuxInputPrompt(tty)
	if err != nil || !ready {
		t.Fatalf("matching pane TTY: ready=%v err=%v", ready, err)
	}
	if got := readPiTmuxCalls(t, calls); got != 1 {
		t.Fatalf("matching TTY pane reads = %d, want 1", got)
	}
}

func installStaticPiTmux(t *testing.T, tty, text string) string {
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
  printf '%s\n' "$PI_TEST_TEXT"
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
	t.Setenv("PI_TEST_TEXT", text)
	return calls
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
