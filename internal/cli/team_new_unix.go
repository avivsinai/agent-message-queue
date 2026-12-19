//go:build unix

package cli

import (
	"fmt"
	"os"
	"syscall"
)

func execTeamBoardCompanion(path string, args []string) error {
	if err := syscall.Exec(path, append([]string{"amq-board"}, args...), os.Environ()); err != nil {
		return fmt.Errorf("exec amq-board: %w", err)
	}
	return nil
}
