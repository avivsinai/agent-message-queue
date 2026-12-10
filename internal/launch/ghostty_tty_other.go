//go:build !darwin

package launch

import "fmt"

func readGhosttyTTYColumns(string) (int, error) {
	return 0, fmt.Errorf("Ghostty tty geometry requires macOS")
}
