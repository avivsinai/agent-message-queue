//go:build unix

package launch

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

func validateAgyAcquirePlatform() error { return nil }

func configureAgyAcquireProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

type agyAcquireStop struct {
	// The spawned provider itself was live immediately before this call
	// stopped the still-owned same-UID group. Descendant cleanup cannot
	// excuse an earlier provider failure.
	liveProviderSignaled bool
}

func stopAgyAcquireProcess(cmd *exec.Cmd) (agyAcquireStop, error) {
	if cmd.Process == nil {
		return agyAcquireStop{}, os.ErrProcessDone
	}
	ctx, cancel := boundedAgyCleanupContext()
	defer cancel()
	for {
		liveProvider := false
		members, err := inspectOwnedAgyAcquireGroup(ctx, cmd.Process.Pid)
		if err != nil {
			return agyAcquireStop{}, err
		}
		live := false
		for _, member := range members {
			if member.uid != os.Getuid() {
				return agyAcquireStop{}, fmt.Errorf("agy group %d has a different-owner member; no group stop", cmd.Process.Pid)
			}
			memberLive := !strings.HasPrefix(member.state, "Z") && !strings.Contains(member.state, "E")
			if memberLive {
				live = true
			}
			if member.pid == cmd.Process.Pid && memberLive {
				liveProvider = true
			}
		}
		if !live {
			// A preexisting provider kill/exit cannot be stolen as proof of
			// controller authority. Its completed Wait decides natural exit.
			return agyAcquireStop{}, nil
		}
		// Keep the unreaped leader reserving this numeric PGID. No other
		// waiter has authority to reap before the result is established.
		err = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return agyAcquireStop{}, err
		}
		if err != nil {
			return agyAcquireStop{}, err
		}
		select {
		case <-ctx.Done():
			return agyAcquireStop{}, fmt.Errorf("stop owned agy group: %w", ctx.Err())
		case <-time.After(20 * time.Millisecond):
			return agyAcquireStop{liveProviderSignaled: liveProvider}, nil
		}
	}
}

type agyAcquireMember struct {
	pid   int
	uid   int
	state string
}

func inspectOwnedAgyAcquireGroup(ctx context.Context, group int) ([]agyAcquireMember, error) {
	probe := exec.CommandContext(ctx, "ps", agyAcquireGroupListArgs()...)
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
	var members []agyAcquireMember
	for lineNo, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue // Normal trailing newline from ps.
		}
		if len(fields) != 4 {
			return nil, fmt.Errorf("parse agy process inspection row %d", lineNo+1)
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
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
		members = append(members, agyAcquireMember{pid: pid, uid: uid, state: fields[3]})
	}
	return members, nil
}

func verifyAgyAcquireStopped(ctx context.Context, cmd *exec.Cmd) error {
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
