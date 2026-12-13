//go:build unix

package fsq

import (
	"os"
	"syscall"
)

// SingleLink reports whether a regular file has exactly one directory entry.
func SingleLink(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 1
}
