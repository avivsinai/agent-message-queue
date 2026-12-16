//go:build !windows

package dialog

import (
	"errors"

	"golang.org/x/sys/unix"
)

func boardPIDAlive(pid int) bool {
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}
