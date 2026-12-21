//go:build !darwin

package fsq

import "os"

// stateBatchFileSyncForTest injects File.Sync for a one-file full flush.
var stateBatchFileSyncForTest func(*os.File) error
