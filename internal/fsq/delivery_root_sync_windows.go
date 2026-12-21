//go:build windows

package fsq

var packageSyncDirFaultForTest func(dir string) error

func (r *DeliveryRoot) syncDir(dir string) error {
	if r.syncDirForTest != nil {
		return r.syncDirForTest(dir)
	}
	if packageSyncDirFaultForTest != nil {
		return packageSyncDirFaultForTest(r.displayPath(dir))
	}
	if syncDirPlatformFaultForTest != nil {
		return syncDirPlatformFaultForTest()
	}
	return r.syncDirPlatform(dir)
}

// syncDirPlatform is implemented in sync_windows_impl.go (FlushFileBuffers on
// a FILE_FLAG_BACKUP_SEMANTICS directory handle).
