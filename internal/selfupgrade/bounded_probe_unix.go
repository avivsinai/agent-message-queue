//go:build darwin || linux

package selfupgrade

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/procgroup"
)

func configureBoundedProbe(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return nil
		}
		if err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL); err != nil &&
			!errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}
}

// A descendant that calls setsid can escape this process group; that remains
// an explicit limitation of bounded probe cleanup.
func cleanupBoundedProbeProcessGroup(ctx context.Context, pid int) error {
	return procgroup.CleanupAfterWait(ctx, pid)
}
