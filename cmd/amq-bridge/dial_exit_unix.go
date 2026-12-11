//go:build unix

package main

import (
	"errors"
	"os/exec"
	"syscall"
)

// dialChildExitError maps the transport's own failure to the command's exit
// code: a normal exit N keeps N, a signal death maps to 128+N. A nil or
// non-exit error is not the child's exit and maps to nothing.
func dialChildExitError(waitErr error) (error, bool) {
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) {
		return nil, false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok {
		return nil, false
	}
	if status.Signaled() {
		return commandError{code: 128 + int(status.Signal()), err: waitErr}, true
	}
	if code := exit.ExitCode(); code > 0 {
		return commandError{code: code, err: waitErr}, true
	}
	return nil, false
}
