//go:build darwin || linux

package selfupgrade

import (
	"os"

	"golang.org/x/sys/unix"
)

func openControllerStateFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = unix.Close(fd)
	}
	return file, nil
}
