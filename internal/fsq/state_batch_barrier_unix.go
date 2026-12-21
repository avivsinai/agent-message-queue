//go:build !darwin && !windows

package fsq

// syncStateBatchBarrier adds a directory sync after the existing per-file
// flush on platforms whose ordinary file sync is already a full flush.
func (r *DeliveryRoot) syncStateBatchBarrier(dir string) error {
	return r.syncDir(dir)
}

func isStateBatchBarrierUnsupported(error) bool { return false }
