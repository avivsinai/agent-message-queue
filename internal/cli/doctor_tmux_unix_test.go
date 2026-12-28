//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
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
	const focusWarning = "focus-events is on and the input guard is on for claude: the guard reads each focus change as typing"
	for _, row := range []struct {
		name, passthrough, focusEvents string
		guard                          bool
		status, message                string
	}{
		{"passthrough off", "off", "off", false, "warn", "allow-passthrough is off: tmux passes no wake notice to the terminal; set it to all"},
		{"passthrough on", "on", "off", false, "warn", "allow-passthrough is on: tmux passes a wake notice to the terminal only from a visible pane; set it to all"},
		{"passthrough all", "all", "off", false, "ok", "allow-passthrough all, focus-events off"},
		{"focus events with the guard on", "all", "on", true, "warn", focusWarning},
		{"focus events with the guard off", "all", "on", false, "ok", "allow-passthrough all, focus-events on"},
	} {
		t.Run(row.name, func(t *testing.T) {
			log := installFakeTmux(t)
			t.Setenv("FAKE_TMUX_PASSTHROUGH", row.passthrough)
			t.Setenv("FAKE_TMUX_FOCUS_EVENTS", row.focusEvents)
			if row.guard {
				guardOn(t)
			}
			check := findDoctorCheck(t, runDoctorMailboxJSON(t, root).Checks, "tmux")
			if check.Status != row.status || !strings.HasPrefix(check.Message, row.message) {
				t.Fatalf("tmux check = %#v, want %s starting %q", check, row.status, row.message)
			}
			commands := readFakeTmuxLog(t, log)
			for _, want := range []string{"show-options -gwv allow-passthrough", "show-options -sv focus-events"} {
				if !slices.Contains(commands, want) {
					t.Fatalf("tmux commands = %q, missing %q", commands, want)
				}
			}
			for _, command := range commands {
				if !strings.HasPrefix(command, "show-options ") {
					t.Fatalf("doctor ran tmux %q; it may only read options", command)
				}
			}
		})
	}
}
