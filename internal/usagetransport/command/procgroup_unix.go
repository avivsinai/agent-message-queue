//go:build unix

package command

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/procgroup"
)

// groups reports whether the child can run in a process group the runner
// kills as a whole.
const groups = true

// ownGroup starts the command in its own process group and makes
// cancellation kill the whole group, so descendants die with the command.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}

// killGroup kills what remains after Wait. The process-group ID is safe
// only while a group member exists; it could be reused after an empty group.
func killGroup(ctx context.Context, cmd *exec.Cmd) error {
	return procgroup.CleanupAfterWait(ctx, cmd.Process.Pid)
}
