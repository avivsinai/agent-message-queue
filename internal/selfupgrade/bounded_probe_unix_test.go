//go:build darwin || linux

package selfupgrade

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const boundedProbeTestPIDEnv = "AMQ_TEST_BOUNDED_PROBE_PID_FILE"

func TestRunBoundedProbeKillsDetachedStdioChildAfterSuccess(t *testing.T) {
	pid, output, err := runBoundedProbeShellTest(t, `
sleep 60 >/dev/null 2>&1 &
printf '%s' "$!" > "$AMQ_TEST_BOUNDED_PROBE_PID_FILE"
printf 'probe-ok\n'
`)
	if err != nil {
		t.Fatalf("RunBoundedProbe() error = %v, want success", err)
	}
	if string(output) != "probe-ok\n" {
		t.Fatalf("RunBoundedProbe() output = %q, want probe-ok", output)
	}
	waitForBoundedProbeChildExit(t, pid)
}

func TestRunBoundedProbeKillsChildHoldingStdoutAfterWaitDelay(t *testing.T) {
	const waitDelay = 50 * time.Millisecond
	started := time.Now()
	pid, _, err := runBoundedProbeShellTestWithDelay(t, `
sleep 60 &
printf '%s' "$!" > "$AMQ_TEST_BOUNDED_PROBE_PID_FILE"
printf 'probe-ok\n'
`, waitDelay)
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("RunBoundedProbe() error = %v, want ErrWaitDelay", err)
	}
	if elapsed := time.Since(started); elapsed > waitDelay+2*time.Second {
		t.Fatalf("RunBoundedProbe() took %v, want at most %v", elapsed, waitDelay+2*time.Second)
	}
	waitForBoundedProbeChildExit(t, pid)
}

func TestRunBoundedProbeIncludesTrimmedStderrInError(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = RunBoundedProbe(ctx, shell, []string{"-c", "printf 'codesign: invalid signature  \\n' >&2; exit 1"}, BoundedProbeOptions{})
	if err == nil || !strings.Contains(err.Error(), "stderr: codesign: invalid signature") {
		t.Fatalf("RunBoundedProbe() error = %v, want trimmed stderr diagnostic", err)
	}
}

func runBoundedProbeShellTest(t *testing.T, script string) (int, []byte, error) {
	t.Helper()
	return runBoundedProbeShell(t, script, 0)
}

func runBoundedProbeShellTestWithDelay(t *testing.T, script string, waitDelay time.Duration) (int, []byte, error) {
	t.Helper()
	return runBoundedProbeShell(t, script, waitDelay)
}

func runBoundedProbeShell(t *testing.T, script string, waitDelay time.Duration) (int, []byte, error) {
	t.Helper()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "child.pid")
	env := append(os.Environ(), boundedProbeTestPIDEnv+"="+pidPath)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	opts := BoundedProbeOptions{Env: env}
	var output []byte
	if waitDelay == 0 {
		output, err = RunBoundedProbe(ctx, shell, []string{"-c", script}, opts)
	} else {
		output, err = runBoundedProbe(ctx, shell, []string{"-c", script}, opts, waitDelay)
	}
	data, readErr := os.ReadFile(pidPath)
	if readErr != nil {
		t.Fatalf("read child PID: %v", readErr)
	}
	pid, parseErr := strconv.Atoi(string(data))
	if parseErr != nil || pid <= 0 {
		t.Fatalf("child PID = %q, parse error = %v", data, parseErr)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid, output, err
}

func waitForBoundedProbeChildExit(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("child PID %d is still alive after bounded probe cleanup: %v", pid, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
