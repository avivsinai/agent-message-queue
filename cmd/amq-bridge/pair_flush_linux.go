//go:build linux

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// flushStdinInput discards type-ahead terminal input so the y/N prompt reads
// only an answer typed after the fingerprints were shown. Best effort: a
// non-terminal stdin is left untouched.
func flushStdinInput() {
	if !pairStdinIsTerminal() {
		return
	}
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, os.Stdin.Fd(), uintptr(unix.TCFLSH), uintptr(unix.TCIFLUSH))
	_ = errno
}
