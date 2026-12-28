//go:build unix

package launch

import (
	"fmt"
	"os"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/lock"
	"golang.org/x/sys/unix"
)

func tryExecutionLock(file *os.File) (bool, error) {
	acquired, err := lock.TryLock(file)
	if err != nil {
		return false, err
	}
	return acquired, nil
}

// inheritExecutionLock leaves the descriptor open only across the final
// provider exec. Setup helpers run while FD_CLOEXEC is still set.
func inheritExecutionLock(file *os.File) error {
	_, err := unix.FcntlInt(file.Fd(), unix.F_SETFD, 0)
	return err
}

func executionLockFileIdentity(info os.FileInfo) (uint64, uint64, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("execution lock stat is not syscall.Stat_t")
	}
	return uint64(stat.Dev), uint64(stat.Ino), nil
}

func executionLockIdentityMatches(info os.FileInfo, evidence *ExecutionLock) bool {
	device, inode, err := executionLockFileIdentity(info)
	return err == nil && device == evidence.Device && inode == evidence.Inode
}
