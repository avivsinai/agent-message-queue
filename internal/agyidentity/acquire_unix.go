//go:build unix

package agyidentity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"syscall"
)

func configureAcquireProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func stopAcquireProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	} else if err != nil {
		// macOS returns EPERM for a group containing only an already-exited
		// owner. Wait + verifyAcquireStopped distinguishes it from a live
		// group whose cleanup was actually refused.
		return err
	}
	return nil
}

func verifyAcquireStopped(ctx context.Context, cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return fmt.Errorf("agy identity acquisition has no owned process")
	}
	// Pure verification: the owner stopped this group once before Wait. Never
	// send another signal here. The group's identity is fixed at Start.
	err := syscall.Kill(-cmd.Process.Pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return err
	}
	probe := exec.CommandContext(ctx, "ps", "-x", "-o", "pgid=,state=", "-g", fmt.Sprint(cmd.Process.Pid))
	probe.WaitDelay = 100 * time.Millisecond
	output, err := probe.Output()
	if err != nil && (len(output) != 0 || ctx.Err() != nil) {
		return fmt.Errorf("inspect bounded agy group after completed Wait: %w", err)
	}
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != fmt.Sprint(cmd.Process.Pid) {
			continue
		}
		if !strings.HasPrefix(fields[1], "Z") && !strings.Contains(fields[1], "E") {
			return fmt.Errorf("agy owned process group %d has a live member after Wait (state %s)", cmd.Process.Pid, fields[1])
		}
	}
	return nil
}

func isRequestedAgyStop(state *os.ProcessState) bool {
	if state == nil {
		return false
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	return ok && status.Signal() == syscall.SIGKILL
}
