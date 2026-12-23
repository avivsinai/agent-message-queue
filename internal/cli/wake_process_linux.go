//go:build linux

package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func procFileGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func inspectWakeProcessPlatform(pid int) wakeProcessInfo {
	if !processAlive(pid) {
		return wakeProcessInfo{PID: pid}
	}
	return inspectWakeProcRecordAt("/proc", pid)
}

// inspectWakeProcRecordAt inspects the procfs record of a process already
// known to be alive; it never consults the host process table.
func inspectWakeProcRecordAt(proc string, pid int) wakeProcessInfo {
	info := wakeProcessInfo{PID: pid, Running: true}

	info.BootID = readWakeBootIDPlatform()

	statPath := fmt.Sprintf("%s/%d/stat", proc, pid)
	if data, err := os.ReadFile(statPath); err == nil {
		token, running, parseErr := launch.InspectProcessStatAt(proc, pid, data)
		info.StartToken, info.Running, info.InspectError = token, running, parseErr
		if !running || parseErr != nil {
			return info
		}
	} else if procFileGone(err) {
		// The process ended between the liveness probe and this read:
		// gone, not an inspect error.
		info.Running = false
		return info
	} else {
		info.InspectError = err
	}

	if exe, err := os.Readlink(fmt.Sprintf("%s/%d/exe", proc, pid)); err == nil {
		info.Executable = exe
	} else if info.InspectError == nil {
		info.InspectError = err
	}

	if cmdline, err := os.ReadFile(fmt.Sprintf("%s/%d/cmdline", proc, pid)); err == nil {
		info.Args = splitProcCmdline(cmdline)
	}

	return info
}

func splitProcCmdline(raw []byte) []string {
	parts := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	args := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			args = append(args, part)
		}
	}
	return args
}
