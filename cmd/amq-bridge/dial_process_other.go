//go:build !unix

package main

import (
	"errors"
	"os"
	"os/exec"
)

// Platforms without process groups retain the command timeout but cannot
// promise descendant cleanup.
func setDialProcessGroup(*exec.Cmd) {}

func killDialProcessGroup(*exec.Cmd) error { return nil }

func setForegroundDialProcess(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return cmd.Process.Kill()
	}
}

func killDialProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
