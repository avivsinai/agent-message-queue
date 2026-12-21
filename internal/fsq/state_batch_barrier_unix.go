//go:build !darwin && !windows

package fsq

import (
	"errors"
	"syscall"
)

// syncStateBatchBarrier adds a directory sync after the existing per-file
// flush on platforms whose ordinary file sync is already a full flush.
func (r *DeliveryRoot) syncStateBatchBarrier(dir string) error {
	return r.syncDir(dir)
}

func isStateBatchBarrierUnsupported(err error) bool {
	return errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EINVAL)
}
