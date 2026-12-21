//go:build darwin

package fsq

import (
	"os"
	"syscall"
)

// flushStateBatchFile moves file data to the drive without the whole-drive
// F_FULLFSYNC barrier. The batch directory barrier follows before publication.
func flushStateBatchFile(file *os.File) error {
	if packageFileSyncFaultForTest != nil {
		return packageFileSyncFaultForTest()
	}
	return syscall.Fsync(int(file.Fd()))
}
