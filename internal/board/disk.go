//go:build unix

package board

import (
	"path/filepath"
	"syscall"
)

// DiskFreeFunc reads available bytes on the queue root's volume. Returning nil
// means the read failed; the floor must then avoid naming disk as the cause.
type DiskFreeFunc func(string) *uint64

// DiskFreeQueueRoot reads the base queue's own volume. Several session roots
// on the same filesystem still yield one fleet incident; roots on different
// filesystems deliberately yield no disk diagnosis rather than a guessed one.
func DiskFreeQueueRoot(root string) *uint64 {
	if root == "" {
		return nil
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(root, &fs); err != nil {
		return nil
	}
	free := uint64(fs.Bavail) * uint64(fs.Bsize)
	return &free
}
