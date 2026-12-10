//go:build darwin

package launch

import (
	"fmt"
	"strings"

	"golang.org/x/sys/unix"
)

func readGhosttyTTYColumns(path string) (int, error) {
	if !validGhosttyTTYPath(path) {
		return 0, fmt.Errorf("invalid ghostty tty path")
	}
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
		return 0, fmt.Errorf("ghostty tty reported zero columns")
	}
	return int(size.Col), nil
}

func validGhosttyTTYPath(path string) bool {
	suffix, ok := strings.CutPrefix(path, "/dev/ttys")
	if !ok || suffix == "" {
		return false
	}
	for _, r := range suffix {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
