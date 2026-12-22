//go:build windows

package fsq

// Windows full-flushes every staged file. Only the post-publish directory sync
// is needed; an unsupported directory handle remains a no-op there as on main.
func (r *DeliveryRoot) syncStateBatchBarrier(string) error { return nil }

func isStateBatchBarrierUnsupported(error) bool { return false }
