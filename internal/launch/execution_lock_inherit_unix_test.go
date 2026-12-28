//go:build unix

package launch

import (
	"testing"

	"golang.org/x/sys/unix"
)

// Regression: cxgm.3 review fixed point 4; setup helpers inherited the seat
// lock because close-on-exec was cleared before they started.
func TestExecutionLockInheritsOnlyAtFinalExec(t *testing.T) {
	_, capability, _ := writeLockOnlyTicket(t, ClaudeProvider)
	defer func() { _ = capability.Close() }()
	flags, err := unix.FcntlInt(uintptr(capability.file.Fd()), unix.F_GETFD, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flags&unix.FD_CLOEXEC == 0 {
		t.Fatal("execution lock is inheritable during provider setup")
	}
	if err := inheritExecutionLock(capability.file); err != nil {
		t.Fatal(err)
	}
	flags, err = unix.FcntlInt(uintptr(capability.file.Fd()), unix.F_GETFD, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flags&unix.FD_CLOEXEC != 0 {
		t.Fatal("execution lock is not inheritable at final provider exec")
	}
}
