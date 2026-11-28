package ownedfile

import (
	"os"
	"syscall"
)

func SameIdentity(a, b os.FileInfo) bool {
	sa, oa := a.Sys().(*syscall.Stat_t)
	sb, ob := b.Sys().(*syscall.Stat_t)
	return oa && ob && sa.Dev == sb.Dev && sa.Ino == sb.Ino && sa.Ctimespec == sb.Ctimespec
}
