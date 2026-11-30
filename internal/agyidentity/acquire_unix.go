//go:build unix

package agyidentity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func validateAcquirePlatform() error { return nil }

func configureAcquireProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func stopAcquireProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	ctx, cancel := boundedAgyCleanupContext()
	defer cancel()
	for {
		// The unreaped leader keeps this group identifier owned throughout
		// stopping. Confirm every member's ownership BEFORE any signal.
		members, probeErr := inspectOwnedAcquireGroup(ctx, cmd.Process.Pid)
		if probeErr != nil {
			return probeErr
		}
		live := false
		for _, member := range members {
			if member.uid != os.Getuid() {
				return fmt.Errorf("agy group %d has a different-owner member; refusing another group signal", cmd.Process.Pid)
			}
			if !strings.HasPrefix(member.state, "Z") && !strings.Contains(member.state, "E") {
				live = true
			}
		}
		if !live {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, syscall.EPERM) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("stop owned agy group: %w", ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

type acquireMember struct {
	uid   int
	state string
}

func inspectOwnedAcquireGroup(ctx context.Context, group int) ([]acquireMember, error) {
	probe := exec.CommandContext(ctx, "ps", acquireGroupListArgs()...)
	probe.WaitDelay = 100 * time.Millisecond
	var stderr strings.Builder
	probe.Stderr = &stderr
	out, err := probe.Output()
	if err != nil {
		failure := new(exec.ExitError)
		emptySelection := errors.As(err, &failure) && failure.ExitCode() == 1 && len(out) == 0 && stderr.Len() == 0
		if !emptySelection {
			return nil, fmt.Errorf("owned agy group inspection: %w", errors.Join(err, errors.New(strings.TrimSpace(stderr.String()))))
		}
	}
	var members []acquireMember
	for lineNo, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue // Normal trailing newline from ps.
		}
		if len(fields) != 4 {
			return nil, fmt.Errorf("parse agy process inspection row %d", lineNo+1)
		}
		if _, err := strconv.Atoi(fields[0]); err != nil {
			return nil, fmt.Errorf("parse agy process inspection pid: %w", err)
		}
		pgid, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("parse agy process inspection PGID: %w", err)
		}
		if pgid != group {
			continue
		}
		uid, err := strconv.Atoi(fields[1])
		if err != nil {
			return nil, fmt.Errorf("parse agy process inspection UID: %w", err)
		}
		members = append(members, acquireMember{uid: uid, state: fields[3]})
	}
	return members, nil
}

func verifyAcquireStopped(ctx context.Context, cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return fmt.Errorf("agy identity acquisition has no owned process")
	}
	for {
		err := syscall.Kill(-cmd.Process.Pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil && !errors.Is(err, syscall.EPERM) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("read-only agy post-Wait proof: %w", ctx.Err())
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
