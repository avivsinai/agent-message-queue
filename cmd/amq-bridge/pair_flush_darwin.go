//go:build darwin

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// flushStdinInput discards type-ahead terminal input so the y/N prompt reads
// only an answer typed after the fingerprints were shown. A terminal
// flush failure stops confirmation. Non-terminal input is left untouched.
func flushStdinInput() error {
	if !pairStdinIsTerminal() {
		return nil
	}
	// TIOCFLUSH with FREAD discards pending input only, not output.
	return unix.IoctlSetPointerInt(int(os.Stdin.Fd()), unix.TIOCFLUSH, 1 /* FREAD */)
}
