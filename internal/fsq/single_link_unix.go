//go:build unix

package fsq

import (
	"os"
	"syscall"
)

// SingleLink reports whether a regular file has exactly one directory entry.
func SingleLink(info os.FileInfo) bool {
	return LinkCount(info) == 1
}

// LinkCount returns the number of directory entries, or zero if unavailable.
func LinkCount(info os.FileInfo) uint64 {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	return uint64(st.Nlink)
}
