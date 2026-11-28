//go:build unix

package cli

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// cursorOwnProcessGroup starts the command in its own process group and
// makes cancellation kill the whole group, so a grandchild that holds the
// output pipe cannot outlive the create-chat bound. The same pattern runs
// internal/usagetransport/command's bounded children.
func cursorOwnProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
