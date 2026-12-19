//go:build !linux && !darwin && !freebsd

package main

import (
	"os"
	"os/signal"
)

func flushTeamNewTerminalInput(int) error { return nil }

func protectTeamNewSignals() func() {
	signal.Ignore(os.Interrupt)
	return func() { signal.Reset(os.Interrupt) }
}
