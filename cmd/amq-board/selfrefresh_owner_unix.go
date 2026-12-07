//go:build darwin || linux

package main

import (
	"os"
	"syscall"
)

// ownedUID surfaces the owner UID from an os.FileInfo for sealed-record
// adoption. Both Darwin and Linux carry a *syscall.Stat_t under FileInfo
// .Sys(); other platforms use the build-mirror stub.
func ownedUID(info os.FileInfo) uint32 {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ^uint32(0)
	}
	return stat.Uid
}
