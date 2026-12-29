//go:build !unix && !windows

package main

import "os/exec"

// killProcessGroupOnCancel keeps the default cancellation, which kills the
// command's process; RunLimited closes its pipes after a bounded grace, and
// RunStream's WaitDelay bounds only stderr (stdout is read until EOF).
func killProcessGroupOnCancel(*exec.Cmd) {}

// pidAlive cannot probe a process here, so every recorded serve counts as
// alive; a client checks the pid itself.
func pidAlive(int) bool { return true }
