//go:build linux

package terminalrelay

import "golang.org/x/sys/unix"

const terminalGetConfiguration = unix.TCGETS
