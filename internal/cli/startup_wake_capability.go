//go:build darwin || linux

package cli

import "github.com/avivsinai/agent-message-queue/internal/wakelock"

func wakeHasStartupMarkerSemantics(lock wakelock.Lock) bool {
	return lock.StartupHoldCapability == wakelock.StartupHoldMarkerV1
}

var requestCoopWakeRestart = requestWakeRestart

func (c *coopExecRun) ensureReusedWakeStartupCapability() error {
	if wakeHasStartupMarkerSemantics(inspectWakeLock(c.root, c.agentHandle).Lock) {
		c.wakeMarkerOnly = true
		c.wakeReused = false
		return nil
	}
	before := inspectWakeLock(c.root, c.agentHandle)
	if _, err := requestCoopWakeRestart(c.root, c.agentHandle); err != nil {
		return ActionRequiredError("wake capability required: restart the reused wake before provider start: %v; temporary limit: exact-owner retire capability", err)
	}
	after := inspectWakeLock(c.root, c.agentHandle)
	if after.Lock.Generation == "" || after.Lock.Generation == before.Lock.Generation || !wakeHasStartupMarkerSemantics(after.Lock) {
		return ActionRequiredError("wake capability required: the restarted wake did not advertise %s; temporary limit: exact-owner retire capability", wakelock.StartupHoldMarkerV1)
	}
	c.wakeMarkerOnly = true
	c.wakeReused = false
	return nil
}
