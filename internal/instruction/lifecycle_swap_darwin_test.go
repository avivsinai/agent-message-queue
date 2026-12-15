//go:build darwin

package instruction

import "golang.org/x/sys/unix"

func swapDirectories(a, b string) error { return unix.RenamexNp(a, b, unix.RENAME_SWAP) }
