//go:build darwin || linux

package xferv3

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// HoldPID keeps the up lock while fn runs and writes the running version beside
// the PID. Existing pidfiles without the version line remain valid readers' input.
func HoldPID(root, version string, fn func() error) error {
	path := pidPath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	ok, err := lock.TryLock(file)
	if err != nil {
		return fmt.Errorf("up pidfile: %w", err)
	}
	if !ok {
		return ErrUpRunning
	}
	defer func() { _ = lock.Unlock(file) }()
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.WriteString(strconv.Itoa(os.Getpid()) + "\nversion=" + version + "\n"); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	return fn()
}
