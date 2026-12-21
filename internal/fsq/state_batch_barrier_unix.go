//go:build !windows

package fsq

import "errors"

// syncStateBatchBarrier flushes the staged batch's directory and reports an
// unsupported flush so its caller can full-flush every staged file instead.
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
	syncErr := file.Sync()
	closeErr := file.Close()
	if syncErr != nil {
		if isSyncUnsupported(syncErr) {
			return errors.New("directory sync unsupported")
		}
		return syncErr
	}
	return closeErr
}
