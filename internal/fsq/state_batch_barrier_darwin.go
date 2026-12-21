//go:build darwin

package fsq

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

// stateBatchFullFsyncFaultForTest injects the raw F_FULLFSYNC result.
var stateBatchFullFsyncFaultForTest func() error

// syncStateBatchBarrier issues one raw full flush. Go's File.Sync can hide an
// unsupported F_FULLFSYNC by silently downgrading it to fsync.
func (r *DeliveryRoot) syncStateBatchBarrier(dir string) error {
	if r.syncDirForTest != nil {
		return r.syncDirForTest(dir)
	}
	if packageSyncDirFaultForTest != nil {
		return packageSyncDirFaultForTest(r.displayPath(dir))
	}
	file, err := r.root.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	for {
		if stateBatchFullFsyncFaultForTest != nil {
			err = stateBatchFullFsyncFaultForTest()
		} else {
			_, err = unix.FcntlInt(file.Fd(), unix.F_FULLFSYNC, 0)
		}
		if err != syscall.EINTR {
			break
		}
	}
	if !isStateBatchBarrierUnsupported(err) {
		return err
	}
	for {
		err = syscall.Fsync(int(file.Fd()))
		if err != syscall.EINTR {
			return err
		}
	}
}

func isStateBatchBarrierUnsupported(err error) bool {
	return errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EINVAL)
}
