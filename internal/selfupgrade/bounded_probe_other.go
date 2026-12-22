//go:build !darwin && !linux

package selfupgrade

import (
	"context"
	"os/exec"
)

func configureBoundedProbe(*exec.Cmd) {}

func cleanupBoundedProbeProcessGroup(context.Context, int) error { return nil }
