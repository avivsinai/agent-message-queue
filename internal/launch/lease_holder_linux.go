//go:build linux

package launch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func inspectProcessPlatform(pid int) processInfo {
	info := processInfo{PID: pid}
	if !processAlive(pid) {
		return info
	}
	info.Running = true
	if bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		info.BootID = strings.TrimSpace(string(bootID))
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		info.InspectError = err
		return info
	}
	return inspectProcessStatAt("/proc", pid, info, data)
}

func inspectProcessStatAt(proc string, pid int, info processInfo, data []byte) processInfo {
	token, running, err := inspectProcessAt(proc, pid, data, os.ReadFile)
	info.Running = running
	info.StartToken = token
	info.InspectError = err
	return info
}

// InspectProcessStatAt inspects a process and, for a dead-looking leader, its
// tasks. proc is the procfs root; data is the leader's initial stat contents.
func InspectProcessStatAt(proc string, pid int, data []byte) (string, bool, error) {
	return inspectProcessAt(proc, pid, data, os.ReadFile)
}

func inspectProcessAt(proc string, pid int, data []byte, readFile func(string) ([]byte, error)) (string, bool, error) {
	token, state, err := linuxProcIdentity(string(data))
	if err != nil {
		return "", true, err
	}
	if state != "Z" && state != "X" {
		return token, true, nil
	}
	live, err := linuxAnyTaskLive(proc, pid, readFile)
	if err != nil {
		return "", true, err
	}
	leader, err := readFile(filepath.Join(proc, strconv.Itoa(pid), "stat"))
	if procFileGone(err) {
		return token, false, nil
	}
	if err != nil {
		return "", true, err
	}
	newToken, newState, err := linuxProcIdentity(string(leader))
	if err != nil {
		return "", true, err
	}
	if live || (newState != "Z" && newState != "X") {
		return newToken, true, nil
	}
	return newToken, false, nil
}

func linuxAnyTaskLive(proc string, pid int, readFile func(string) ([]byte, error)) (bool, error) {
	dir, err := os.Open(filepath.Join(proc, strconv.Itoa(pid), "task"))
	if procFileGone(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	for {
		entries, err := dir.ReadDir(128)
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil && procFileGone(err) {
			// The whole leader vanished mid-scan; the caller re-reads the
			// leader's stat, which decides.
			return false, nil
		}
		if err != nil {
			return false, err
		}
		for _, entry := range entries {
			data, err := readFile(filepath.Join(proc, strconv.Itoa(pid), "task", entry.Name(), "stat"))
			if err != nil {
				if procFileGone(err) {
					continue
				}
				return false, err
			}
			_, state, err := linuxProcIdentity(string(data))
			if err != nil {
				return false, err
			}
			if state != "Z" && state != "X" {
				return true, nil
			}
		}
	}
}

func procFileGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func linuxProcIdentity(stat string) (startToken string, state string, err error) {
	endComm := strings.LastIndex(stat, ")")
	if endComm < 0 || endComm+2 >= len(stat) {
		return "", "", fmt.Errorf("malformed proc stat")
	}
	fields := strings.Fields(stat[endComm+2:])
	const startTimeIndex = 22 - 3
	if len(fields) <= startTimeIndex {
		return "", "", fmt.Errorf("proc stat missing starttime")
	}
	if len(fields[0]) != 1 {
		return "", "", fmt.Errorf("proc stat has malformed state")
	}
	return fields[startTimeIndex], fields[0], nil
}

func parentProcessIDPlatform(pid int) (int, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	stat := string(data)
	endComm := strings.LastIndex(stat, ")")
	if endComm < 0 || endComm+2 >= len(stat) {
		return 0, fmt.Errorf("malformed proc stat")
	}
	fields := strings.Fields(stat[endComm+2:])
	if len(fields) < 2 {
		return 0, fmt.Errorf("proc stat missing ppid")
	}
	return strconv.Atoi(fields[1])
}

// pidNamespace is the inode of this process's pid namespace, or empty when
// it cannot be read.
func pidNamespace() string {
	link, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return ""
	}
	inode, ok := strings.CutPrefix(link, "pid:[")
	if !ok {
		return ""
	}
	return strings.TrimSuffix(inode, "]")
}

// linuxUserHZ is the clock-tick rate of /proc/<pid>/stat starttime, the
// fixed USER_HZ of the Linux userspace ABI.
const linuxUserHZ = 100

// processStartTime is the wall-clock start second of a start token, which
// on Linux is stat starttime in clock ticks since boot, added to the boot
// time from /proc/stat (the same computation as ps lstart). The boot time
// has whole-second precision, so the start does too.
func processStartTime(token string) (time.Time, error) {
	ticks, err := strconv.ParseInt(token, 10, 64)
	if err != nil || ticks < 0 {
		return time.Time{}, fmt.Errorf("process start token %q is malformed", token)
	}
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, err
	}
	for _, line := range strings.Split(string(stat), "\n") {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			boot, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil || boot <= 0 {
				break
			}
			return time.Unix(boot+ticks/linuxUserHZ, 0), nil
		}
	}
	return time.Time{}, fmt.Errorf("boot time unavailable")
}
