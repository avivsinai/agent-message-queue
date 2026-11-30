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
	// Strictly read-only after completed os.Process.Wait. The one authority
	// action remains in Acquire's read/cancel select, never in this probe.
	for {
		err := syscall.Kill(-cmd.Process.Pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil && !errors.Is(err, syscall.EPERM) {
			return fmt.Errorf("verify agy identity acquisition stopped: %w", err)
		}
		output, err := exec.CommandContext(ctx, "ps", "-axo", "pgid=,state=").Output()
		if err != nil {
			return fmt.Errorf("inspect agy identity process group after Wait: %w", err)
		}
		foundLive := false
		for _, line := range strings.Split(string(output), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 || fields[0] != fmt.Sprint(cmd.Process.Pid) {
				continue
			}
			if !strings.HasPrefix(fields[1], "Z") && !strings.Contains(fields[1], "E") {
				foundLive = true
			}
		}
		if !foundLive {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("agy identity cleanup probe: %w", ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func isRequestedAgyStop(state *os.ProcessState) bool {
	if state == nil {
		return false
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	return ok && status.Signal() == syscall.SIGKILL
}
