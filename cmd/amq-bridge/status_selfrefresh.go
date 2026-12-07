package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

var (
	readInstalledUpVersion = func() string {
		path, err := selfupgrade.InstalledImage()
		if err != nil {
			return ""
		}
		installed, err := readUpVersionFromInstalledPath(path)
		if err != nil {
			return ""
		}
		return installed
	}
	readUpDisabledSource = func(string) string {
		_, source := selfupgrade.NewKillSwitch(false, nil).Off()
		return source
	}
)

func readUpVersionFromInstalledPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return selfupgrade.ReadEmbeddedVersion(resolved)
}

func readUpRefreshStatus(root string) *upRefreshStatus {
	file, err := os.Open(filepath.Join(root, "bridge", "up.pid"))
	if err != nil {
		return nil
	}
	held, err := lock.TryLockShared(file)
	defer func() { _ = file.Close() }()
	if err != nil || held {
		return nil
	}
	var record []byte
	buffer := make([]byte, 256)
	for total := 0; total < 4096; {
		n, readErr := file.Read(buffer)
		record = append(record, buffer[:n]...)
		total += n
		if readErr != nil {
			break
		}
	}
	lines := strings.Split(strings.TrimSpace(string(record)), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || pid <= 0 {
		return nil
	}
	status := &upRefreshStatus{pid: pid}
	if len(lines) == 1 || lines[1] == "" {
		status.predates = true
		return status
	}
	if len(lines) != 2 {
		return nil
	}
	running, ok := strings.CutPrefix(strings.TrimSpace(lines[1]), "version=")
	if !ok || running == "" {
		return nil
	}
	status.running = running
	status.installed = readInstalledUpVersion()
	status.disabled = readUpDisabledSource(root)
	return status
}
