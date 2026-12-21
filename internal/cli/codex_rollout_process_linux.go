//go:build linux

package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
)

// A rollout discovery process may become non-dumpable after its executable
// link was inspected. Use stat alone after the descriptor read so an expected
// EACCES cannot hide another process's rollout or terminate naming discovery.
var readCodexRolloutProcessStat = func(pid int) ([]byte, error) {
	return os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
}

func codexStableRolloutHolder(pid int, before wakeProcessInfo) (bool, error) {
	data, err := readCodexRolloutProcessStat(pid)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		return false, err
	}
	after, state, flags, parseErr := linuxCodexRolloutProcessIdentity(string(data))
	if parseErr != nil {
		return false, parseErr
	}
	if state == "Z" || state == "X" || flags&0x00000004 != 0 {
		return false, nil
	}
	bootID := currentWakeBootID()
	if bootID == "" {
		return false, errCodexThreadNotReady
	}
	if after != before.StartToken || bootID != before.BootID {
		return false, nil
	}
	return true, nil
}

func linuxCodexRolloutProcessIdentity(stat string) (startToken, state string, flags uint64, err error) {
	endComm := strings.LastIndex(stat, ")")
	if endComm < 0 || endComm+2 >= len(stat) {
		return "", "", 0, fmt.Errorf("malformed proc stat")
	}
	fields := strings.Fields(stat[endComm+2:])
	// fields[0] is field 3 (state), fields[6] is field 9 (flags), and
	// fields[19] is field 22 (starttime).
	if len(fields) <= 19 || len(fields[0]) != 1 {
		return "", "", 0, fmt.Errorf("proc stat missing rollout identity")
	}
	if _, err = fmt.Sscan(fields[6], &flags); err != nil {
		return "", "", 0, fmt.Errorf("proc stat has malformed flags: %w", err)
	}
	return fields[19], fields[0], flags, nil
}
