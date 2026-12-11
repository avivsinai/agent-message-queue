//go:build !unix

package main

import (
	"errors"
	"os/exec"
)

// dialChildExitError maps the transport's own failure to the command's exit
// code. Windows has no signal deaths; a normal exit N keeps N.
func dialChildExitError(waitErr error) (error, bool) {
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) {
		return nil, false
	}
	if code := exit.ExitCode(); code > 0 {
		return commandError{code: code, err: waitErr}, true
	}
	return nil, false
}
