//go:build unix

package cli

import (
	"fmt"
	"os"
	"syscall"
)

func execZapCompanion(path string, args []string) error {
	if err := syscall.Exec(path, append([]string{"amq-zap"}, args...), os.Environ()); err != nil {
		return fmt.Errorf("exec amq-zap: %w", err)
	}
	return nil
}
