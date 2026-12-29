//go:build unix

package launch

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// AllowExec lets the program that replaces this process inherit the lock. The
// descriptor closes on exec until then, so no setup helper can hold the lock:
// start none between this call and the exec.
func (l *ExecutionLock) AllowExec() error {
	if l == nil {
		return nil
	}
	if _, err := unix.FcntlInt(l.file.Fd(), unix.F_SETFD, 0); err != nil {
		return fmt.Errorf("inherit execution lock: %w", err)
	}
	return nil
}
