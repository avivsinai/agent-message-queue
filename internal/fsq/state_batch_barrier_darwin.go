//go:build darwin

package fsq

import (
	"errors"
	"syscall"

	"golang.org/x/sys/unix"
)

var stateBatchFcntlInt = unix.FcntlInt

// syncStateBatchBarrier flushes the staged batch's directory directly. Go's
// File.Sync can silently downgrade F_FULLFSYNC to fsync on darwin.
func (r *DeliveryRoot) syncStateBatchBarrier(dir string) error {
	if err := r.syncDir(dir); err != nil {
		return err
	}
	file, err := r.root.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	for {
		_, err = stateBatchFcntlInt(file.Fd(), unix.F_FULLFSYNC, 0)
		if err != syscall.EINTR {
			return err
		}
	}
}

func isStateBatchBarrierUnsupported(err error) bool {
	return errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENODEV)
}
