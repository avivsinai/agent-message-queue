//go:build darwin || linux

package main

// The standard library sets FD_CLOEXEC on the descriptor returned by
// (*net.TCPListener).File. The next image only inherits descriptors that
// survive the exec, so the hand-over MUST clear that bit before calling
// Replace. After Replace returns I restore the bit on the old descriptor
// so the resumed server does not leak the handle to any future child
// process started on the running image.
//
// These helpers are per-platform because syscall.FcntlFlock is unavailable
// on non-Unix systems; the build mirror in selfrefresh_handover_other.go is
// a typed refusal. Both Unix branches share the same fcntl call.

import (
	"fmt"
	"os"
	"syscall"
)

// clearCloseOnExec removes FD_CLOEXEC from the *os.File f's descriptor so
// it survives a syscall.Exec and remains the listener fd for the next
// image. The test suite injects pipe descriptors and confirms behavior.
func clearCloseOnExec(f *os.File) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_SETFD, 0)
	if errno != 0 {
		return fmt.Errorf("clear FD_CLOEXEC: %w", errno)
	}
	return nil
}

// setCloseOnExec reinstates FD_CLOEXEC on the descriptor — used on the
// resume branch where a returned Replace leaves the listener in the old
// image's hands and we do not want future child processes (the normal
// stop/exec path is one-way) to inherit it.
func setCloseOnExec(f *os.File) error {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_SETFD, syscall.FD_CLOEXEC)
	if errno != 0 {
		return fmt.Errorf("set FD_CLOEXEC: %w", errno)
	}
	return nil
}
