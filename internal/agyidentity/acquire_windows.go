//go:build windows

package agyidentity

import (
	"context"
	"fmt"
	"os"
	"os/exec"
)

type acquireStop struct{ liveProviderSignaled bool }

func validateAcquirePlatform() error {
	return fmt.Errorf("agy interactive identity acquisition is unsupported on Windows")
}

func configureAcquireProcess(cmd *exec.Cmd) {}

// Windows lacks the established owned-group stop primitive used above. Refuse
// at the acquisition boundary rather than pretend direct-PID termination is
// an owned-tree lifetime proof. Capability probing exposes this refusal.
func stopAcquireProcess(cmd *exec.Cmd) (acquireStop, error) {
	return acquireStop{}, fmt.Errorf("agy interactive identity acquisition is available only on Unix process-group hosts")
}

func verifyAcquireStopped(_ context.Context, cmd *exec.Cmd) error {
	return fmt.Errorf("agy interactive identity acquisition is unsupported on Windows")
}

func isRequestedAgyStop(state *os.ProcessState) bool { return false }
