//go:build linux

package cli

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func inspectWakeProcessPlatform(pid int) wakeProcessInfo {
	info := wakeProcessInfo{PID: pid, Running: true}

	info.BootID = readWakeBootIDPlatform()

	statPath := fmt.Sprintf("/proc/%d/stat", pid)
	data, err := os.ReadFile(statPath)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		info.Running = false
		return info
	}
	if err != nil {
		info.InspectError = err
		return info
	}
	token, state, parseErr := linuxProcIdentity(string(data))
	if parseErr != nil {
		info.InspectError = parseErr
		return info
	}
	info.StartToken = token
	if state == "Z" || state == "X" {
		info.Running = false
		return info
	}

	// Executable and argument metadata is supplementary. Process identity for
	// rollout discovery comes from the stat start token and boot ID above: an
	// exiting process can lose its exe link while its stat state is still R.
	if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
		info.Executable = exe
	}

	if cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
		info.Args = splitProcCmdline(cmdline)
	}

	return info
}

func linuxProcIdentity(stat string) (startToken string, state string, err error) {
	endComm := strings.LastIndex(stat, ")")
	if endComm < 0 || endComm+2 >= len(stat) {
		return "", "", fmt.Errorf("malformed proc stat")
	}
	fields := strings.Fields(stat[endComm+2:])
	// fields[0] is stat field 3; flags is field 9 and starttime field 22.
	const flagsIndex = 9 - 3
	const startTimeIndex = 22 - 3
	if len(fields) <= startTimeIndex {
		return "", "", fmt.Errorf("proc stat missing starttime")
	}
	if len(fields[0]) != 1 {
		return "", "", fmt.Errorf("proc stat has malformed state")
	}
	state = fields[0]
	flags, flagsErr := strconv.ParseUint(fields[flagsIndex], 10, 64)
	if flagsErr != nil {
		return "", "", fmt.Errorf("proc stat has malformed flags: %w", flagsErr)
	}
	// PF_EXITING is set in do_exit before the sched state changes to X. Expose
	// that single classification as X so callers do not mistake it for live.
	if flags&0x4 != 0 {
		state = "X"
	}
	return fields[startTimeIndex], state, nil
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
