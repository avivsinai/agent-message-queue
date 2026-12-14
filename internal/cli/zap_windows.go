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
			// The companion owns its diagnostic. Preserve its status without
			// manufacturing another stderr line for amq's top-level printer.
			return &SilentExitError{Code: exitErr.ExitCode()}
		}
		return fmt.Errorf("run amq-zap: %w", err)
	}
	return nil
}
