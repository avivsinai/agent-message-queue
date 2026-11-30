//go:build !darwin

package launch

import "fmt"

func (b *GhosttyBackend) ghosttyMainCell(id string) (TerminalSize, error) {
	return TerminalSize{}, fmt.Errorf("ghostty main layout requires macOS")
}

func (b *GhosttyBackend) ghosttyMainResize(id string, size TerminalSize) error {
	return fmt.Errorf("ghostty main layout requires macOS")
}
