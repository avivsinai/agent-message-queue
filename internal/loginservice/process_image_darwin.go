//go:build darwin

package loginservice

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func processImageVersion(pid int) (string, error) {
	path, err := selfupgrade.ProcessExecutablePath(pid)
	if err != nil {
		return "", err
	}
	if !selfupgrade.InStore(path) {
		mapped, err := selfupgrade.InspectDarwinMappedImage(pid, selfupgrade.ProcessExecutablePath)
		if err != nil {
			return "", err
		}
		path = mapped.Path
	}
	return selfupgrade.ReadEmbeddedVersion(path)
}

func processImageMatches(pid int, installedExe string) (bool, error) {
	running, err := selfupgrade.ProcessExecutablePath(pid)
	if err != nil {
		return false, err
	}
	if selfupgrade.InStore(running) {
		matched, err := selfupgrade.StoredCopyOf(running, installedExe)
		if err != nil {
			return false, fmt.Errorf("compare version-store image: %w", err)
		}
		return matched, nil
	}
	mapped, err := selfupgrade.InspectDarwinMappedImage(pid, selfupgrade.ProcessExecutablePath)
	if err != nil {
		return false, err
	}
	resolved, err := filepath.EvalSymlinks(installedExe)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return false, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false, fmt.Errorf("installed image identity is unavailable")
	}
	return mapped.Identity.Device == uint64(stat.Dev) && mapped.Identity.Inode == stat.Ino, nil
}
