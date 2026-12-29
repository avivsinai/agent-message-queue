//go:build windows

package main

import (
	"errors"
	"os/exec"

	"golang.org/x/sys/windows"
)

// killProcessGroupOnCancel keeps the default cancellation, which kills the
// command's process; RunLimited closes its pipes after a bounded grace, and
// RunStream's WaitDelay bounds only stderr (stdout is read until EOF).
func killProcessGroupOnCancel(*exec.Cmd) {}

// pidAlive reports whether a process with pid still runs. An error that does
// not prove its end, such as a refused access, counts as alive.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return !errors.Is(err, windows.ERROR_INVALID_PARAMETER) && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	const stillActive = 259
	var code uint32
	return windows.GetExitCodeProcess(handle, &code) != nil || code == stillActive
}
