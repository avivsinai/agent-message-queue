//go:build windows

package agyidentity

import (
	"context"
	"os"
	"os/exec"
)

func configureAcquireProcess(*exec.Cmd) {}

func stopAcquireProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	return cmd.Process.Kill()
}

func verifyAcquireStopped(context.Context, *exec.Cmd) error { return nil }

func isRequestedAgyStop(state *os.ProcessState) bool {
	return state != nil && !state.Success()
}
