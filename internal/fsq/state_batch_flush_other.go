//go:build !darwin && !windows

package fsq

import "os"

func flushStateBatchFile(file *os.File) error {
	return file.Sync()
}
