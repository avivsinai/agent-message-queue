//go:build darwin || linux

package cli

import "github.com/avivsinai/agent-message-queue/internal/wakelock"

func wakeHasStartupMarkerSemantics(lock wakelock.Lock) bool {
	return lock.StartupHoldCapability == wakelock.StartupHoldMarkerV1
}

func validateReusedWakeRestart(before, after wakelock.Lock) error {
	if after.Generation == "" || after.Generation == before.Generation || !wakeHasStartupMarkerSemantics(after) {
		return ActionRequiredError("wake capability required: the restarted wake did not advertise %s in a new generation; temporary limit: exact-owner retire capability", wakelock.StartupHoldMarkerV1)
	}
	return nil
}

func (c *coopExecRun) ensureReusedWakeStartupCapability() error {
	if wakeHasStartupMarkerSemantics(inspectWakeLock(c.root, c.agentHandle).Lock) {
		c.wakeMarkerOnly = true
		c.wakeReused = false
		return nil
	}
	before := inspectWakeLock(c.root, c.agentHandle)
	if _, err := requestWakeRestart(c.root, c.agentHandle); err != nil {
		return ActionRequiredError("wake capability required: restart the reused wake before provider start: %v; temporary limit: exact-owner retire capability", err)
	}
	after := inspectWakeLock(c.root, c.agentHandle)
	if err := validateReusedWakeRestart(before.Lock, after.Lock); err != nil {
		return err
	}
	c.wakeMarkerOnly = true
	c.wakeReused = false
	return nil
}
