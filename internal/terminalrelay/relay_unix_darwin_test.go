//go:build darwin

package terminalrelay

import "golang.org/x/sys/unix"

const terminalGetConfiguration = unix.TIOCGETA
