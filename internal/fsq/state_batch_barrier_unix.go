//go:build !darwin && !windows

package fsq

// Files already receive a full sync; temporary names need no pre-publish
// directory barrier before their atomic rename.
func (r *DeliveryRoot) syncStateBatchBarrier(string) error { return nil }

func isStateBatchBarrierUnsupported(error) bool { return false }
