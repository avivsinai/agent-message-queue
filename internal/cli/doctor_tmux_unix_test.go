//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// amq doctor reads the tmux options that decide whether a wake notice from a
// hidden pane reaches the terminal, and whether focus changes hold a guarded
// doorbell. It reads them with show-options and never sets one.
func TestDoctorReportsTmuxNoticeSettings(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "claude"}); err != nil {
		t.Fatal(err)
	}
	root = canonicalWakeRoot(root)
	guardOn := func(t *testing.T) {
		process := inspectWakeProcess(os.Getpid())
		process.Executable = "/opt/amq"
		process.Args = []string{"amq", "wake"}
		stubInspectWakeProcess(t, func(int) wakeProcessInfo { return process })
		stopWake, err := acquireWakeLockWithOptions(root, "claude", wakeLockAcquireOptions{wakeMode: wakeInjectModeRaw})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stopWake)
		dir, err := openExistingWakeAgentDir(root, "claude")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = dir.Close() }()
		status := wakeSettingsAppliedStatus{inputGuard: properInputGuard("claude")}
		if err := recordWakeSettingsApplied(dir, inspectWakeLock(root, "claude"), status, wakeSettingsGuardTimeout); err != nil {
			t.Fatal(err)
		}
	}
	focusStatus, focusMessage := "warn", "focus-events is on and seats run with the input guard on: when a program in a pane turns focus reports on, the guard reads each report as typing"
	if runtime.GOOS == "linux" {
		// Linux has no input guard: every seat reports it off, so focus
		// reports hold no doorbell there and doctor gives no warning.
		focusStatus, focusMessage = "ok", "allow-passthrough all in this pane, focus-events on"
	}
	const iTerm2 = "1 iTerm2 3.7.11"
	for _, row := range []struct {
		name, clients, passthrough, panePassthrough, focusEvents string
		guard, paneGone                                          bool
		status, message                                          string
	}{
		{"passthrough off", iTerm2, "off", "", "off", false, false, "warn", "allow-passthrough is off in this pane: tmux passes no wake notice; set it to all (tmux 3.4 or later; tmux 3.3 has only on, for a visible pane)"},
		{"passthrough on", iTerm2, "on", "", "off", false, false, "warn", "allow-passthrough is on in this pane: tmux passes a wake notice only from a visible pane; a hidden pane needs all (tmux 3.4 or later)"},
		{"passthrough all", iTerm2, "all", "", "off", false, false, "ok", "allow-passthrough all in this pane, focus-events off"},
		{"a pane value wins over the global one", iTerm2, "off", "all", "off", false, false, "ok", "allow-passthrough all in this pane, focus-events off"},
		{"tmux before 3.3 has no passthrough option", iTerm2, "", "", "off", false, false, "warn", "this tmux has no allow-passthrough option (added in tmux 3.3): it passes a wake notice only from a visible pane"},
		{"focus events with the guard on", iTerm2, "all", "", "on", true, false, focusStatus, focusMessage},
		{"focus events with the guard off", iTerm2, "all", "", "on", false, false, "ok", "allow-passthrough all in this pane, focus-events on"},
		{"a pane that is gone", iTerm2, "all", "", "off", false, true, "warn", "could not read the tmux options for this pane: no such pane: %42"},
		{"another terminal gets the title and bell only", "1 WezTerm 20240203-110809-5046fc22", "off", "", "off", false, false, "ok", "the attached terminal gets the title and bell only, focus-events off"},
		{"no terminal named: the advice is for iTerm2 or Ghostty", "", "off", "", "off", false, false, "warn", "allow-passthrough is off in this pane: tmux passes no wake notice; set it to all for a notice in iTerm2 or Ghostty (tmux 3.4 or later"},
	} {
		t.Run(row.name, func(t *testing.T) {
			log := installFakeTmux(t)
			t.Setenv("FAKE_TMUX_CLIENTS", row.clients)
			t.Setenv("FAKE_TMUX_PASSTHROUGH", row.passthrough)
			t.Setenv("FAKE_TMUX_PANE_PASSTHROUGH", row.panePassthrough)
			if row.paneGone {
				t.Setenv("FAKE_TMUX_PANE_GONE", "1")
			}
			t.Setenv("FAKE_TMUX_FOCUS_EVENTS", row.focusEvents)
			if row.guard {
				guardOn(t)
			}
			check := findDoctorCheck(t, runDoctorMailboxJSON(t, root).Checks, "tmux")
			if check.Status != row.status || !strings.HasPrefix(check.Message, row.message) {
				t.Fatalf("tmux check = %#v, want %s starting %q", check, row.status, row.message)
			}
			commands := readFakeTmuxLog(t, log)
			if want := "show-options -pAv -t %42 allow-passthrough"; !slices.Contains(commands, want) {
				t.Fatalf("tmux commands = %q, missing %q", commands, want)
			}
			for _, command := range commands {
				if !strings.HasPrefix(command, "show-options ") && command != tmuxTestClientsQuery {
					t.Fatalf("doctor ran tmux %q; it may only read options", command)
				}
			}
		})
	}
}
