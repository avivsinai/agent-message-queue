//go:build linux

package adoption

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

func fullHostProcessVisibility() error {
	if os.Geteuid() != 0 {
		return errors.New("linux full-host process visibility requires root")
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return fmt.Errorf("read process capabilities: %w", err)
	}
	capabilities, err := effectiveCapabilities(status)
	if err != nil {
		return err
	}
	const capSysPtrace = uint64(1 << 19)
	const capSysAdmin = uint64(1 << 21)
	if capabilities&(capSysPtrace|capSysAdmin) != capSysPtrace|capSysAdmin {
		return errors.New("linux full-host process visibility requires CAP_SYS_PTRACE and CAP_SYS_ADMIN")
	}
	selfNS, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return fmt.Errorf("read own pid namespace: %w", err)
	}
	initNS, err := os.Readlink("/proc/1/ns/pid")
	if err != nil {
		return fmt.Errorf("read pid 1 namespace: %w", err)
	}
	const initialPIDNamespace = "pid:[4026531836]"
	if selfNS != initialPIDNamespace || initNS != initialPIDNamespace {
		return fmt.Errorf("process is outside the initial pid namespace (self=%s pid1=%s)", selfNS, initNS)
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("read proc mount identity: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || fields[4] != "/proc" {
			continue
		}
		separator := -1
		for index, field := range fields {
			if field == "-" {
				separator = index
				break
			}
		}
		if separator < 0 || separator+3 > len(fields) {
			return errors.New("malformed proc mountinfo")
		}
		options := append([]string{}, strings.Split(fields[5], ",")...)
		if separator+2 < len(fields) {
			options = append(options, strings.Split(fields[separator+2], ",")...)
		}
		for _, option := range options {
			if option == "hidepid=invisible" || (strings.HasPrefix(option, "hidepid=") && option != "hidepid=0") {
				return fmt.Errorf("procfs hides processes with %s", option)
			}
		}
		return nil
	}
	return errors.New("procfs mount not found")
}

func effectiveCapabilities(status []byte) (uint64, error) {
	for _, line := range strings.Split(string(status), "\n") {
		value, ok := strings.CutPrefix(line, "CapEff:\t")
		if !ok {
			continue
		}
		var capabilities uint64
		if _, err := fmt.Sscanf(value, "%x", &capabilities); err != nil {
			return 0, fmt.Errorf("parse effective capabilities: %w", err)
		}
		return capabilities, nil
	}
	return 0, errors.New("effective capabilities missing")
}
