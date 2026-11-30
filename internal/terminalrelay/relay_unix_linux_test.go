//go:build linux

package terminalrelay

import "golang.org/x/term"

// Linux retains the original full-state comparison.
func terminalState(fd int) (any, error) {
	return term.GetState(fd)
}
