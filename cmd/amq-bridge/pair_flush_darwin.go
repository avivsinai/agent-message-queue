//go:build darwin

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// flushStdinInput discards type-ahead terminal input so the y/N prompt reads
// only an answer typed after the fingerprints were shown. Best effort: a
// non-terminal stdin is left untouched.
func flushStdinInput() {
	if !pairStdinIsTerminal() {
		return
	}
	// TIOCFLUSH with FREAD discards pending input only, not output.
	_ = unix.IoctlSetPointerInt(int(os.Stdin.Fd()), unix.TIOCFLUSH, 1 /* FREAD */)
}
