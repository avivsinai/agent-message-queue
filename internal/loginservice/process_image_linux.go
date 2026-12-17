//go:build linux

package loginservice

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func processImageVersion(pid int) (string, error) {
	file, err := os.Open(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	return selfupgrade.ReadEmbeddedVersionFromOpenFile(file)
}

func processImageMatches(pid int, installedExe string) (bool, error) {
	file, err := os.Open(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	running, err := file.Stat()
	if err != nil {
		return false, err
	}
	resolved, err := filepath.EvalSymlinks(installedExe)
	if err != nil {
		return false, err
	}
	installed, err := os.Stat(resolved)
	if err != nil {
		return false, err
	}
	return os.SameFile(running, installed), nil
}
