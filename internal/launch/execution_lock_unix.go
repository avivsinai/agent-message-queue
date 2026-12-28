//go:build darwin || linux

package launch

import (
	"os"

	"github.com/avivsinai/agent-message-queue/internal/lock"
	"golang.org/x/sys/unix"
)

func tryExecutionLock(file *os.File) (bool, error) {
	return lock.TryLock(file)
}

func inheritExecutionLock(file *os.File) error {
	flags, err := unix.FcntlInt(file.Fd(), unix.F_GETFD, 0)
	if err != nil {
		return err
	}
	_, err = unix.FcntlInt(file.Fd(), unix.F_SETFD, flags&^unix.FD_CLOEXEC)
	return err
}
