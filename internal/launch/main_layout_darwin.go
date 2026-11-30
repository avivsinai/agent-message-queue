//go:build darwin

package launch

import (
	"context"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// readMainCellFromTTY reports one terminal's size in cells.
func readMainCellFromTTY(path string) (TerminalSize, error) {
	file, err := os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return TerminalSize{}, fmt.Errorf("open terminal tty: %w", err)
	}
	defer func() { _ = file.Close() }()
	size, err := unix.IoctlGetWinsize(int(file.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return TerminalSize{}, fmt.Errorf("read terminal size: %w", err)
	}
	return TerminalSize{Row: size.Row, Col: size.Col}, nil
}

// resizeMainTTY sets one owned terminal's rows through its PTY.
func resizeMainTTY(path string, size TerminalSize) error {
	file, err := os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return fmt.Errorf("open terminal tty: %w", err)
	}
	defer func() { _ = file.Close() }()
	ws := unix.Winsize{Row: size.Row, Col: size.Col}
	if err := unix.IoctlSetWinsize(int(file.Fd()), unix.TIOCSWINSZ, &ws); err != nil {
		return fmt.Errorf("resize terminal: %w", err)
	}
	return nil
}

// ghosttyMainCell reads one owned terminal's size through its PTY.
func (b *GhosttyBackend) ghosttyMainCell(id string) (TerminalSize, error) {
	tty, err := b.ghosttyTerminalTTY(id)
	if err != nil {
		return TerminalSize{}, err
	}
	return readMainCellFromTTY(tty)
}

// ghosttyMainResize changes one owned terminal's rows through its PTY.
func (b *GhosttyBackend) ghosttyMainResize(id string, size TerminalSize) error {
	tty, err := b.ghosttyTerminalTTY(id)
	if err != nil {
		return err
	}
	return resizeMainTTY(tty, size)
}

// ghosttyTerminalTTY asks Ghostty for one terminal's device path and refuses
// any id that does not resolve to exactly one terminal.
func (b *GhosttyBackend) ghosttyTerminalTTY(id string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), backendCommandTimeout)
	defer cancel()
	out, err := b.run(ctx, "terminal-tty", id)
	if err != nil {
		return "", err
	}
	tty := strings.TrimSpace(out)
	if tty == "" || !strings.HasPrefix(tty, "/dev/") {
		return "", fmt.Errorf("ghostty returned no tty for the owned terminal")
	}
	return tty, nil
}
