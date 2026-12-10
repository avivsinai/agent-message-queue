//go:build darwin

package launch

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func readGhosttyTTYColumns(path string) (int, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		return 0, fmt.Errorf("open Ghostty tty: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	size, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil {
		return 0, fmt.Errorf("read Ghostty tty size: %w", err)
	}
	if size.Col == 0 {
		return 0, fmt.Errorf("Ghostty tty reported zero columns")
	}
	return int(size.Col), nil
}
