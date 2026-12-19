//go:build darwin || linux

package cli

import "github.com/avivsinai/agent-message-queue/internal/wakelock"

func wakeHasStartupMarkerSemantics(lock wakelock.Lock) bool {
	return lock.StartupHoldCapability == wakelock.StartupHoldMarkerV1
}

func (c *coopExecRun) ensureReusedWakeStartupCapability() error {
	if wakeHasStartupMarkerSemantics(inspectWakeLock(c.root, c.agentHandle).Lock) {
		c.wakeMarkerOnly = true
	}
	// Unknown capabilities get no Startup hold. Never restart or retire a
	// reused wake from coop exec; its exact owner controls that lifecycle.
	return nil
}
