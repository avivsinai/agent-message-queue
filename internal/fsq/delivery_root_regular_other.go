//go:build !darwin && !linux

package fsq

import "os"

// These builds are not supported targets. Without O_NOFOLLOW the open follows
// symlinks, so file identity (os.SameFile against the lstat gate) is the only
// swap check, matching regular_file_other.go.
func openRegularNoFollowRoot(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}
