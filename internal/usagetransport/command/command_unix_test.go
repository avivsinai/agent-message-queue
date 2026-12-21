//go:build unix

package command

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// Review finding: PR 2776 review asked for this on its own PR; macOS killpg
// can return EPERM while a finished command's process group is still emptying.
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

// Review finding: PR 2776 review asked for this on its own PR; persistent
// macOS killpg EPERM must retain the descendants sentinel and the errno.
func TestKillGroupReportsPersistentEPERM(t *testing.T) {
	calls := 0
	stubKillProcessGroup(t, func(int) error {
		calls++
		return syscall.EPERM
	})
	reply := Run(context.Background(), edge.Command{Path: "/bin/sh", Args: []string{"-c", "exit 0"}})
	if !errors.Is(reply.Err, ErrDescendantsNotKilled) || !errors.Is(reply.Err, syscall.EPERM) || calls != 20 {
		t.Fatalf("persistent EPERM = failure %q, %v, calls %d; want sentinel and errno after 20 signals", reply.Failure, reply.Err, calls)
	}
}

// Review finding: PR 2776 review asked for this on its own PR; a real exited
// process group must succeed without the killpg stub used by the EPERM rows.
func TestRunReapsExitedProcessGroup(t *testing.T) {
	reply := Run(context.Background(), edge.Command{Path: "/bin/sh", Args: []string{"-c", "exit 0"}})
	if reply.Failure != "" {
		t.Fatalf("exited process group = failure %q, %v", reply.Failure, reply.Err)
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
