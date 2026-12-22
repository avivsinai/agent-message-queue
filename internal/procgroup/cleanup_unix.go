//go:build unix

package procgroup

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"
)

const retryDelay = 10 * time.Millisecond

// signalGroup is a fault seam for deterministic cleanup tests.
var signalGroup = func(pgid int) error {
	return syscall.Kill(-pgid, syscall.SIGKILL)
}

// CleanupAfterWait kills descendants left in a reaped child's process group.
// An empty group answers ESRCH. macOS can answer EPERM while exiting members
// leave, so retry that answer for up to two seconds or until ctx ends. A
// persistent EPERM stays an error: the descendants' state is uncertain.
func CleanupAfterWait(ctx context.Context, pgid int) error {
	if pgid <= 1 {
		return fmt.Errorf("unsafe process-group id %d", pgid)
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		err := signalGroup(pgid)
		if err == nil || errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if !errors.Is(err, syscall.EPERM) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-timer.C:
			return err
		case <-time.After(retryDelay):
		}
	}
}
