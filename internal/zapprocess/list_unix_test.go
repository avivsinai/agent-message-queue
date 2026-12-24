//go:build unix

package zapprocess

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Codex review of c18690a51 found that argv0 parsing lost an AMQ executable
// whose path contained a space. Keep kernel executable identity independent
// of argv, and preserve a typed refusal when its start cannot be parsed.
func TestCheckWritersSpacedExecutablePath(t *testing.T) {
	listing := []byte("42 S Sun Dec 13 12:00:00 2026 amq /Applications/My Tools/amq wake check --root /private/path\n" +
		"43 S Sun Nope 13 12:00:00 2026 amq /usr/local/bin/amq drain\n")
	processes, err := parseProcessList(listing)
	if err != nil {
		t.Fatal(err)
	}
	if len(processes) != 2 {
		t.Fatalf("len(processes) = %d, want 2", len(processes))
	}
	if got := strings.Join(processes[0].args, " "); got != "wake check --root /private/path" {
		t.Fatalf("args after spaced argv0 = %q", got)
	}
	err = checkWriters(processes[:1], time.Date(2026, 12, 13, 12, 0, 1, 0, time.Local), 0, remoteScan{})
	var refusal *WritersUnresolvedError
	if !errors.As(err, &refusal) {
		t.Fatalf("error = %v, want typed refusal", err)
	}
	if refusal.PID != 42 || refusal.Executable != "amq" || refusal.Subcommand != "wake" {
		t.Fatalf("refusal = %+v", refusal)
	}
	if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "Tools") {
		t.Fatalf("refusal exposes argv: %v", err)
	}
	err = checkWriters(processes[1:], time.Date(2026, 12, 13, 12, 0, 1, 0, time.Local), 0, remoteScan{})
	if !errors.As(err, &refusal) || refusal.PID != 43 {
		t.Fatalf("unknown start error = %v, want pid 43 typed refusal", err)
	}
}

func TestCheckWritersNewerProcessDoesNotNeedArgv(t *testing.T) {
	// Another plan process can have a rewritten or unusual argv. A known
	// later start is sufficient to pass it without parsing that argv.
	err := checkWriters([]process{{pid: 44, executable: "amq-zap", started: time.Now(), startKnown: true}}, time.Now().Add(-time.Minute), 0, remoteScan{})
	if err != nil {
		t.Fatal(err)
	}
}

// Bead agent-message-queue-x709: plan refused because of an amq process that
// had ended and only waited for its parent to collect it.
func TestListProcessesLeavesOutEndedProcess(t *testing.T) {
	if os.Getenv("ZAPPROCESS_TEST_CHILD") == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	// A copy, not a symlink: macOS names a process after the resolved file.
	amq := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(amq, image, 0o700); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(amq, "-test.run=^TestListProcessesLeavesOutEndedProcess$")
	child.Env = append(os.Environ(), "ZAPPROCESS_TEST_CHILD=1")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = child.Wait()
	})
	listed := func() bool {
		processes, err := listProcesses(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(processes, func(p process) bool { return p.pid == child.Process.Pid })
	}
	if !listed() {
		t.Fatal("running amq process is not listed")
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(4 * time.Second); listed(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("ended amq process is still listed")
		}
	}

	// A short ended row is not a parse error. In "Zl" other threads still run.
	processes, err := parseProcessList([]byte("41 Z\n" +
		"42 ZN Sun Dec 13 12:00:00 2026 amq <defunct>\n" +
		"43 Zl Sun Dec 13 12:00:00 2026 amq [amq] <defunct>\n" +
		"44 ?E Sun Dec 13 12:00:00 2026 amq (amq)\n"))
	if err != nil || len(processes) != 2 || processes[0].pid != 43 || processes[1].pid != 44 {
		t.Fatalf("processes = %+v, %v; want pids 43 and 44", processes, err)
	}
	if _, err := parseProcessList([]byte("45 Sun Dec 13 12:00:00 2026 amq amq send\n")); err == nil {
		t.Fatal("row without a state was accepted")
	}
}
