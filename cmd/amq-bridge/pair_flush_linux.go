//go:build linux

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// flushStdinInput discards type-ahead terminal input so the y/N prompt reads
// only an answer typed after the fingerprints were shown. A terminal
// flush failure stops confirmation. Non-terminal input is left untouched.
func flushStdinInput() error {
	if !pairStdinIsTerminal() {
		return nil
	}
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, os.Stdin.Fd(), uintptr(unix.TCFLSH), uintptr(unix.TCIFLUSH))
	if errno != 0 {
		return errno
	}
	return nil
}
