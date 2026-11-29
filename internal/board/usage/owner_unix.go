//go:build unix

package usage

import (
	"errors"
	"os"
	"syscall"
)

func ownedByCurrentUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return int(st.Uid) == os.Geteuid()
}

// openRecordedNoFollow opens a seat-recorded session file once without
// following a final symlink or blocking on a FIFO or device.
func openRecordedNoFollow(path string) (*os.File, string) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, "symlink"
		}
		return nil, "unreadable"
	}
	return f, ""
}
