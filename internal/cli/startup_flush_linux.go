//go:build linux

package cli

import "golang.org/x/sys/unix"

func flushTerminalInput(fd int) error {
	return unix.IoctlSetPointerInt(fd, unix.TCFLSH, unix.TCIFLUSH)
}
