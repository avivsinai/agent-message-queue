//go:build darwin || linux

package selfupgrade

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
	"golang.org/x/sys/unix"
)

func lockControllerState(path string) (*os.File, error) {
	if path == "" {
		return nil, errors.New("self-upgrade lock path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("prepare self-upgrade state directory: %w", err)
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open self-upgrade state lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = unix.Close(fd)
		return nil, errors.New("allocate self-upgrade state lock")
	}
	failed := true
	defer func() {
		if failed {
			_ = file.Close()
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return nil, errors.New("self-upgrade state lock is not a private regular file")
	}
	if err := ownedfile.ValidatePathOwnership("self-upgrade state lock", path, info); err != nil {
		return nil, err
	}
	if err := lock.Lock(file); err != nil {
		return nil, fmt.Errorf("lock self-upgrade state: %w", err)
	}
	failed = false
	return file, nil
}
