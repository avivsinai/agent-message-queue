//go:build windows

package fsq

import "os"

// The Windows batch path keeps its existing File.Sync implementation.
func flushStateBatchFile(file *os.File) error {
	return syncFile(file)
}
