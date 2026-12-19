//go:build darwin || freebsd

package main

import (
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

func flushTeamNewTerminalInput(fd int) error {
	return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, unix.TCIFLUSH)
}

func protectTeamNewSignals() func() {
	signal.Ignore(os.Interrupt, syscall.SIGHUP)
	return func() { signal.Reset(os.Interrupt, syscall.SIGHUP) }
}
