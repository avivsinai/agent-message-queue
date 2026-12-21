//go:build unix

package command

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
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

const (
	killGroupAttempts   = 20
	killGroupRetryDelay = 10 * time.Millisecond
)

// killProcessGroup is a fault seam that only tests replace.
var killProcessGroup = func(pgid int) error {
	return syscall.Kill(-pgid, syscall.SIGKILL)
}

// killGroup kills what is left of the child's process group after the
// child was reaped. A process group id stays reserved while any member
// lives, so the signal reaches only descendants still in the child's group;
// an empty group answers ESRCH, which is success. Descendants are not the
// runner's children: their parent of last resort reaps them. EPERM is
// retried, because macOS returns it while exiting members leave, for up to
// killGroupAttempts attempts with killGroupRetryDelay between them, or until
// ctx is done.
func killGroup(ctx context.Context, cmd *exec.Cmd) error {
	var err error
	for attempt := 0; attempt < killGroupAttempts; attempt++ {
		err = killProcessGroup(cmd.Process.Pid)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if !errors.Is(err, syscall.EPERM) {
			return err
		}
		// macOS can return EPERM while only exiting members remain. Give
		// those members a short bound to leave the group before reporting
		// uncertain descendants.
		if attempt < killGroupAttempts-1 {
			if ctx.Err() != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return err
			case <-time.After(killGroupRetryDelay):
				if ctx.Err() != nil {
					return err
				}
			}
		}
	}
	return err
}
