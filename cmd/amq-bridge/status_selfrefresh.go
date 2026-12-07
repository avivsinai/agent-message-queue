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
		installed, err := selfupgrade.ReadEmbeddedVersion(path)
		if err != nil {
			return ""
		}
		return installed
	}
	readUpDisabledSource = func(root string) string {
		status := newUpStatusController(root).Status()
		if status.State != selfupgrade.StateDisabled {
			return ""
		}
		return status.DisabledReason
	}
)

func readUpRefreshStatus(root string) *upRefreshStatus {
	file, err := os.Open(filepath.Join(root, "bridge", "up.pid"))
	if err != nil {
		return nil
	}
	held, err := lock.TryLock(file)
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
	if err := file.Close(); err != nil {
		return nil
	}
	lines := strings.Split(string(record), "\n")
	pid, err := strconv.Atoi(lines[0])
	if err != nil || pid <= 0 {
		return nil
	}
	status := &upRefreshStatus{pid: pid}
	status.predates = len(lines) < 2 || lines[1] == ""
	running, ok := strings.CutPrefix(lines[1], "version=")
	if (!ok || running == "") && !status.predates {
		return nil
	}
	status.running = running
	status.installed = readInstalledUpVersion()
	status.disabled = readUpDisabledSource(root)
	return status
}

func newUpStatusController(root string) *selfupgrade.Controller {
	return selfupgrade.NewController(selfupgrade.Config{ProcessKey: "status", BinaryName: "amq-bridge", RunningVersion: version, StateDir: root + "/bridge"})
}
