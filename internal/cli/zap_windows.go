//go:build windows

package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
)

func execZapCompanion(path string, args []string) error {
	cmd := exec.Command(path, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// The companion owns its diagnostic. Do not add an amq prefix.
			return WithExitCode(exitErr.ExitCode(), nil)
		}
		return fmt.Errorf("run amq-zap: %w", err)
	}
	return nil
}
