//go:build linux

package codex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/writerlock"
)

// openFilesMaxFDs bounds the descriptors read from one process.
const openFilesMaxFDs = 4096

func holderLockHeld(path string, holder launch.HolderIdentity) (bool, error) {
	return writerlock.HeldBy(context.Background(), path, holder.PID)
}

// openFilePaths is the path of each file process pid holds open.
func openFilePaths(pid int) ([]string, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("invalid process id %d", pid)
	}
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(entries) > openFilesMaxFDs {
		return nil, fmt.Errorf("process %d holds more than %d descriptors", pid, openFilesMaxFDs)
	}
	var paths []string
	for _, e := range entries {
		if path, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil && filepath.IsAbs(path) {
			paths = append(paths, path)
		}
	}
	return paths, nil
}
