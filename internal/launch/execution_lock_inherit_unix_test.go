//go:build unix

package launch

import (
	"testing"

	"golang.org/x/sys/unix"
)

// Review of the design: a wake or setup helper that inherits the lock would
// keep an ended seat live.
func TestExecutionLockInheritsOnlyAtFinalExec(t *testing.T) {
	held := startLockedSeat(t, newExecutionFixture(t))
	closesOnExec := func() bool {
		flags, err := unix.FcntlInt(held.file.Fd(), unix.F_GETFD, 0)
		if err != nil {
			t.Fatal(err)
		}
		return flags&unix.FD_CLOEXEC != 0
	}
	if !closesOnExec() {
		t.Fatal("setup helpers inherit the execution lock")
	}
	if err := held.AllowExec(); err != nil {
		t.Fatal(err)
	}
	if closesOnExec() {
		t.Fatal("the provider does not inherit the execution lock")
	}
}
