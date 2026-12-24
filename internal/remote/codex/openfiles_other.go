//go:build !darwin && !linux

package codex

import (
	"errors"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func holderLockHeld(string, launch.HolderIdentity) (bool, error) {
	return false, errors.New("writer-lock holder identity is unavailable on this platform")
}

func openFilePaths(int) ([]string, error) {
	return nil, errors.New("another process's open files are unavailable on this platform")
}
