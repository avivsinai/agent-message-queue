//go:build darwin || linux

package workspace

import (
	"os"
	"syscall"
)

func zapPathDevice(path string) (uint64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, zapRefuse("UNSUPPORTED_LAYOUT", "cannot inspect staging device: %v", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, zapRefuse("UNSUPPORTED_LAYOUT", "cannot inspect staging device")
	}
	return uint64(stat.Dev), nil
}
