//go:build darwin

package cli

import (
	"os"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

func sameWakeFileIdentity(a, b os.FileInfo) bool { return ownedfile.SameIdentity(a, b) }

func captureWakeFileIdentity(info os.FileInfo) (wakeFileIdentity, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return wakeFileIdentity{}, false
	}
	return wakeFileIdentity{
		Device:    uint64(stat.Dev),
		Inode:     uint64(stat.Ino),
		CTimeSec:  int64(stat.Ctimespec.Sec),
		CTimeNsec: int64(stat.Ctimespec.Nsec),
	}, true
}

func matchesWakeFileIdentity(identity wakeFileIdentity, info os.FileInfo) bool {
	current, ok := captureWakeFileIdentity(info)
	return ok && identity == current
}
