//go:build windows

package fsq

// Windows full-flushes every staged file before this barrier. The ordinary
// directory sync treats an unsupported directory handle as a no-op, so the
// barrier adds no independent error classification here.
func (r *DeliveryRoot) syncStateBatchBarrier(dir string) error {
	return r.syncDir(dir)
}

func isStateBatchBarrierUnsupported(error) bool { return false }
