//go:build darwin

package usagecache

import (
	"os"
	"syscall"
)

func historyFileIdentity(info os.FileInfo) (device, inode uint64, changeNS int64, ok bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, 0, false
	}
	return uint64(stat.Dev), stat.Ino, stat.Ctimespec.Sec*1e9 + stat.Ctimespec.Nsec, true
}
