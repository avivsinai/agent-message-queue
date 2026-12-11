//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func killDialProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func setDialProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}

// foregroundDialTTY holds one pairing transport's terminal ownership: the
// saved termios, the saved foreground process group, and the /dev/tty handle
// passed to the child as its controlling-terminal fd.
type foregroundDialTTY struct {
	tty      *os.File
	saved    *term.State
	savedGrp int
	armed    bool
}

// prepareForegroundDialTTY snapshots the terminal state and foreground group
// before a foreground child starts. Without a terminal it returns an
// unarmed holder and the child runs without a group of its own.
func prepareForegroundDialTTY() (*foregroundDialTTY, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return &foregroundDialTTY{}, nil
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open controlling terminal: %w", err)
	}
	saved, err := term.GetState(fd)
	if err != nil {
		_ = tty.Close()
		return nil, fmt.Errorf("read terminal state: %w", err)
	}
	grp, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP)
	if err != nil {
		_ = tty.Close()
		return nil, fmt.Errorf("read foreground group: %w", err)
	}
	return &foregroundDialTTY{tty: tty, saved: saved, savedGrp: grp, armed: true}, nil
}

// close releases the reopened tty handle.
func (t *foregroundDialTTY) close() {
	if t.tty != nil {
		_ = t.tty.Close()
		t.tty = nil
	}
}

// restore gives the terminal's foreground group back to the caller, restores
// termios, and closes the tty. SIGTTOU is ignored around tcsetpgrp so a
// backgrounded caller cannot be stopped by its own restore.
func (t *foregroundDialTTY) restore() {
	if !t.armed {
		return
	}
	mask := syscall.Signal(syscall.SIGTTOU)
	_ = signalIgnore(mask)
	_ = unix.IoctlSetPointerInt(int(t.tty.Fd()), unix.TIOCSPGRP, t.savedGrp)
	signal.Reset(mask)
	if t.saved != nil {
		_ = term.Restore(int(os.Stdin.Fd()), t.saved)
	}
	t.close()
	t.armed = false
}

// applyForegroundDialProcess runs the child in its own process group and
// makes that group the terminal's foreground group: the child performs
// tcsetpgrp on the passed tty fd at fork, so transport prompts (ssh
// unknown-host key, password, key passphrase) reach the operator's terminal.
// Cancel kills the whole group; the holder restores the caller's foreground
// group and termios after the wait.
func applyForegroundDialProcess(cmd *exec.Cmd, holder *foregroundDialTTY) {
	if !holder.armed {
		setForegroundDialProcess(cmd)
		return
	}
	cmd.ExtraFiles = []*os.File{holder.tty}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:    true,
		Foreground: true,
		// With Foreground, Ctty is a descriptor number in the parent
		// process (unlike Setctty, which indexes the child's files).
		Ctty: int(holder.tty.Fd()),
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}

// signalIgnore stops SIGTTOU delivery for the tcsetpgrp window and returns
// a function that puts the previous disposition back.
func signalIgnore(sig syscall.Signal) func() {
	signal.Ignore(sig)
	return func() {
		signal.Reset(sig)
	}
}

func killDialProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

// setForegroundDialProcess is the no-terminal fallback: the child stays in
// the caller's foreground group; Cancel kills the child itself.
func setForegroundDialProcess(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return cmd.Process.Kill()
	}
}
