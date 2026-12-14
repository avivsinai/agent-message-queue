//go:build !unix

package main

import "os/exec"

// killProcessGroupOnCancel keeps the default cancellation, which kills the
// command's process; RunLimited's pipe close and RunStream's WaitDelay bound
// pipes held by descendants.
func killProcessGroupOnCancel(*exec.Cmd) {}

// pidAlive cannot probe a process here, so every recorded serve counts as
// alive; a client checks the pid itself.
func pidAlive(int) bool { return true }
