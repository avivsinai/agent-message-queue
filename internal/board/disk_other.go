//go:build !unix

package board

import "path/filepath"

// DiskFreeFunc reads available bytes on the queue root's volume. Returning nil
// means the read failed; the floor must then avoid naming disk as the cause.
type DiskFreeFunc func(string) *uint64

// DiskFreeQueueRoot has no supported volume probe on this platform. A missing
// reading must not be rendered as low disk space.
func DiskFreeQueueRoot(root string) *uint64 {
	if root == "" {
		return nil
	}
	if _, err := filepath.Abs(root); err != nil {
		return nil
	}
	return nil
}
