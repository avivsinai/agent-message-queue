//go:build !darwin

package launch

import "fmt"

func readGhosttyTTYColumns(string) (int, error) {
	return 0, fmt.Errorf("ghostty tty geometry requires macOS")
}
