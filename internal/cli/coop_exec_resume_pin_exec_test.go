//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/creack/pty"
)

// coop exec runs the resume with the pin of the backend that read the mode.
// The rows above drive the decision and the pin step one by one; this row
// goes through coop exec itself and stops at the exec. A launch with no
// wake of its own keeps a daemon seat on the daemon's answer: it does not
// ask the seat's own app-server.
func TestCoopExecRunsTheResumeWithItsBackendsPin(t *testing.T) {
	for _, tc := range []struct {
		name, features, line string
		// pinned is whether the command line gets -C <launch directory>.
		pinned bool
	}{
		{"daemon feature off", codexDaemonOffFeatures, "from this seat's own app-server is unset; pinned -C (launch directory)", true},
		{"daemon with no answer", codexDaemonOnFeatures, "from the Codex daemon is unknown; no pin", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			setCodexTerminalForTest(t, "xterm-256color")
			master, terminal, err := pty.Open()
			if err != nil {
				t.Fatal(err)
			}
			stdin, stdout := os.Stdin, os.Stdout
			os.Stdin, os.Stdout = terminal, terminal
			t.Cleanup(func() {
				os.Stdin, os.Stdout = stdin, stdout
				_ = terminal.Close()
				_ = master.Close()
			})
			h, config, launchDir, _ := newCodexProperModeHarness(t)
			bin := fakeResumeCodexForTest(t, config, launchDir, tc.features)
			sentinel := errors.New("exec sentinel")
			oldExec := coopExecProcess
			t.Cleanup(func() { coopExecProcess = oldExec })
			var argv []string
			coopExecProcess = func(_ string, args []string, _ []string) error {
				argv = args
				return sentinel
			}
			var runErr error
			stderr := captureWakeStderr(t, func() {
				runErr = runCoopExec([]string{"--root", h.root, "--me", "codex", "--no-wake", "--named=false", bin, "resume", resumePinThread})
			})
			if !errors.Is(runErr, sentinel) {
				t.Fatalf("coop exec error = %v, want exec sentinel", runErr)
			}
			command := strings.Join(argv, " ")
			pinned := strings.Contains(command, " -C "+launchDir+" resume "+resumePinThread)
			if pinned != tc.pinned || strings.Contains(command, "tui.resume_cwd") {
				t.Fatalf("command = %q; want -C pin %v and no tui.resume_cwd override", command, tc.pinned)
			}
			if line := "codex resume: tui.resume_cwd " + tc.line; !strings.Contains(stderr, line) {
				t.Fatalf("stderr = %q, want %q", stderr, line)
			}
		})
	}
}
