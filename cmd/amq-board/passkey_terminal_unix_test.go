//go:build !windows

package main

import (
	"os"
	"syscall"
)

func setPasskeyTerminalNonblocking(file *os.File) error {
	return syscall.SetNonblock(int(file.Fd()), true)
}
