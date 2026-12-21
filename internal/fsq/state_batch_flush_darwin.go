//go:build darwin

package fsq

import (
	"errors"
	"os"
	"syscall"
)

// stateBatchPlainFsyncForTest injects the raw Fsync result.
var stateBatchPlainFsyncForTest func(int) error

// stateBatchFileSyncForTest injects File.Sync for a one-file full flush.
var stateBatchFileSyncForTest func(*os.File) error

// flushStateBatchFile moves file data to the drive without the whole-drive
// F_FULLFSYNC barrier. A multi-file directory barrier follows before publication.
func flushStateBatchFile(file *os.File) error {
	if packageFileSyncFaultForTest != nil {
		return packageFileSyncFaultForTest()
	}
	for {
		var err error
		if stateBatchPlainFsyncForTest != nil {
			err = stateBatchPlainFsyncForTest(int(file.Fd()))
		} else {
			err = syscall.Fsync(int(file.Fd()))
		}
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
