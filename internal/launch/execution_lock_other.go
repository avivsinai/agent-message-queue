//go:build !unix

package launch

import (
	"os"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func tryExecutionLock(*os.File) (bool, error) {
	return false, lock.ErrUnsupported
}

func inheritExecutionLock(*os.File) error {
	return nil
}

func executionLockFileIdentity(os.FileInfo) (uint64, uint64, error) {
	return 0, 0, lock.ErrUnsupported
}

func executionLockIdentityMatches(os.FileInfo, *ExecutionLock) bool {
	return false
}
