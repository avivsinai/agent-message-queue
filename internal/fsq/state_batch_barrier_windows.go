//go:build windows

package fsq

// Windows directory syncs retain their existing error mapping. Unsupported
// directory flushes are detected by the same errno set as the platform helper.
func (r *DeliveryRoot) syncStateBatchBarrier(dir string) error {
	if r.syncDirForTest != nil {
		return r.syncDirForTest(dir)
	}
	if packageSyncDirFaultForTest != nil {
		return packageSyncDirFaultForTest(r.displayPath(dir))
	}
	return r.syncDirPlatform(dir)
}
