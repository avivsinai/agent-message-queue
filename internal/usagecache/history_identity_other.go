//go:build !darwin && !linux

package usagecache

import "os"

func historyFileIdentity(os.FileInfo) (device, inode uint64, changeNS int64, ok bool) {
	return 0, 0, 0, false
}
