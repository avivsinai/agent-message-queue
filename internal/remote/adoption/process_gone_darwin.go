//go:build darwin

package adoption

import (
	"errors"

	"golang.org/x/sys/unix"
)

func processGone(pid int) bool {
	if errors.Is(unix.Kill(pid, 0), unix.ESRCH) {
		return true
	}
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && proc != nil && proc.Proc.P_stat == 5
}
