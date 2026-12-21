//go:build unix

package command

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// macOS kill of a process group returns EPERM while its members finish
// exiting. The retry must wait for the empty group instead of failing the run.
func TestKillGroupRetriesEPERMUntilEmpty(t *testing.T) {
	calls := 0
	stubKillProcessGroup(t, func(int) error {
		calls++
		if calls == 1 {
			return syscall.EPERM
		}
		return syscall.ESRCH
	})
	reply := Run(context.Background(), edge.Command{Path: "/bin/sh", Args: []string{"-c", "exit 0"}})
	if reply.Failure != "" || calls != 2 {
		t.Fatalf("EPERM then empty = failure %q, %v, calls %d; want success after two signals", reply.Failure, reply.Err, calls)
	}
}

// macOS kill of a process group returns EPERM while its members finish
// exiting. Persistent EPERM must retain the cleanup failure and the errno.
func TestKillGroupReportsPersistentEPERM(t *testing.T) {
	calls := 0
	stubKillProcessGroup(t, func(int) error {
		calls++
		return syscall.EPERM
	})
	reply := Run(context.Background(), edge.Command{Path: "/bin/sh", Args: []string{"-c", "exit 0"}})
	if !errors.Is(reply.Err, syscall.EPERM) || !strings.Contains(reply.Err.Error(), "descendants not killed: operation not permitted") || calls != killGroupAttempts {
		t.Fatalf("persistent EPERM = failure %q, %v, calls %d; want cleanup message and errno after %d signals", reply.Failure, reply.Err, calls, killGroupAttempts)
	}
}

// macOS kill of a process group returns EPERM while its members finish
// exiting. A cancelled context stops a persistent EPERM retry after one attempt.
// The exited child's own group is empty, so a missed signal stub gets ESRCH
// without signaling any process outside this test.
func TestKillGroupStopsWhenContextIsDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	stubKillProcessGroup(t, func(int) error {
		calls++
		return syscall.EPERM
	})
	cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", "exit 0")
	ownGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("wait for child: %v", err)
	}
	err := killGroup(ctx, cmd)
	if !errors.Is(err, syscall.EPERM) || calls != 1 {
		t.Fatalf("cancelled context with persistent EPERM = %v, calls %d; want EPERM after one signal", err, calls)
	}
}

func stubKillProcessGroup(t *testing.T, signal func(int) error) {
	t.Helper()
	old := killProcessGroup
	killProcessGroup = signal
	t.Cleanup(func() { killProcessGroup = old })
}

// PR #1235 review: a child that exited normally left its descendants
// running. The defect lives at the process boundary, so this runs a real
// shell.
func TestRunKillsDescendantsOfANormalExit(t *testing.T) {
	reply := Run(context.Background(), edge.Command{
		Path:   "sh",
		Args:   []string{"-c", "sleep 30 </dev/null >/dev/null 2>&1 & echo $!"},
		MaxOut: 64,
	})
	if reply.Failure != "" {
		t.Fatalf("run failed: %s %v", reply.Failure, reply.Err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(reply.Stdout)))
	if err != nil {
		t.Fatalf("no descendant pid in %q", reply.Stdout)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
	}
	t.Fatalf("descendant %d still alive after the child exited", pid)
}
