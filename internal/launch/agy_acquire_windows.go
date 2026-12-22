//go:build windows

package launch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
)

type agyAcquireStop struct{ liveProviderSignaled bool }

func validateAgyAcquirePlatform() error {
	return fmt.Errorf("agy interactive identity acquisition is unsupported on Windows")
}

func configureAgyAcquireProcess(cmd *exec.Cmd) {}

// Windows lacks the established owned-group stop primitive used above. Refuse
// at the acquisition boundary rather than pretend direct-PID termination is
// an owned-tree lifetime proof. Capability probing exposes this refusal.
func stopAgyAcquireProcess(cmd *exec.Cmd) (agyAcquireStop, error) {
	return agyAcquireStop{}, fmt.Errorf("agy interactive identity acquisition is available only on Unix process-group hosts")
}

func verifyAgyAcquireStopped(_ context.Context, cmd *exec.Cmd) error {
	return fmt.Errorf("agy interactive identity acquisition is unsupported on Windows")
}

func isRequestedAgyStop(state *os.ProcessState) bool { return false }
