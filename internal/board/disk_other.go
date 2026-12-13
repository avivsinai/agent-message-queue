//go:build !unix

package board

// DiskFreeFunc reads available bytes on the queue root's volume. Returning nil
// means the read failed; the floor must then avoid naming disk as the cause.
type DiskFreeFunc func(string) *uint64

// DiskFreeQueueRoot has no supported volume probe on this platform. A missing
// reading must not be rendered as low disk space.
func DiskFreeQueueRoot(string) *uint64 {
	return nil
}
