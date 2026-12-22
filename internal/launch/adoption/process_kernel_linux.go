//go:build linux

package adoption

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
)

const linuxPFKthread = 0x00200000

func processKernelOnly(pid int) (bool, error) {
	_, exeErr := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if !errors.Is(exeErr, fs.ErrNotExist) {
		return false, nil
	}
	args, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false, err
	}
	if len(args) != 0 {
		return false, nil
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false, err
	}
	stat := string(data)
	end := strings.LastIndex(stat, ")")
	if end < 0 || end+2 >= len(stat) {
		return false, errors.New("malformed proc stat")
	}
	fields := strings.Fields(stat[end+2:])
	const flagsIndex = 9 - 3
	if len(fields) <= flagsIndex {
		return false, errors.New("proc stat missing flags")
	}
	flags, err := strconv.ParseUint(fields[flagsIndex], 10, 64)
	if err != nil {
		return false, fmt.Errorf("parse proc flags: %w", err)
	}
	return flags&linuxPFKthread != 0, nil
}
