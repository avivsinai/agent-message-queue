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

// foregroundDialTTY is the no-terminal-platform stub: foreground children
// keep the caller's group and only the direct child is killed.
type foregroundDialTTY struct{ armed bool }

func prepareForegroundDialTTY() (*foregroundDialTTY, error) {
	return &foregroundDialTTY{}, nil
}

func (t *foregroundDialTTY) close() {}

func (t *foregroundDialTTY) restore() {}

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

func applyForegroundDialProcess(cmd *exec.Cmd, _ *foregroundDialTTY) {
	setForegroundDialProcess(cmd)
}
