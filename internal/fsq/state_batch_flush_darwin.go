//go:build darwin

package fsq

import (
	"errors"
	"os"
	"syscall"
)

// flushStateBatchFile moves file data to the drive without the whole-drive
// F_FULLFSYNC barrier. The batch directory barrier follows before publication.
func flushStateBatchFile(file *os.File) error {
	if packageFileSyncFaultForTest != nil {
		return packageFileSyncFaultForTest()
	}
	for {
		err := syscall.Fsync(int(file.Fd()))
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
