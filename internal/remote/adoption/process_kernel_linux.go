//go:build linux

package adoption

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

func processKernelOnly(pid int) (bool, error) {
	_, exeErr := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if !errors.Is(exeErr, fs.ErrNotExist) {
		return false, nil
	}
	args, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false, err
	}
	return len(args) == 0, nil
}
