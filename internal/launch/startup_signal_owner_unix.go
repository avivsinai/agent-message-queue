//go:build darwin || linux

package launch

import (
	"os"
	"syscall"
)

func startupSignalFileOwnedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}
