//go:build linux

package instruction

import "golang.org/x/sys/unix"

func swapDirectories(a, b string) error {
	return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
}
