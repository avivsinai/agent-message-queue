package cli

import "time"

const (
	presenceSourceNotifierLive   = "notifier_live"
	presenceSourceHookLive       = "hook_live"
	presenceSourceRecentActivity = "recent_activity"
)

func recentPresence(lastSeen string) bool {
	t, err := time.Parse(time.RFC3339Nano, lastSeen)
	return err == nil && time.Since(t) < 10*time.Minute
}

// resolvePresenceSource says why an agent counts as active, or "" when
// nothing shows that it is: a live wake rings it, a wait hook of its Claude
// Code session holds its doorbell, or its presence is recent.
func resolvePresenceSource(root, agent string, recentActivity bool) string {
	return inspectWakeLock(root, agent).presenceSource(root, agent, recentActivity)
}

func (inspection wakeLockInspection) presenceSource(root, agent string, recentActivity bool) string {
	if inspection.Status == wakeLockValid && inspection.IdentityConfirmed {
		return presenceSourceNotifierLive
	}
	if coopWaitRuns(root, agent) {
		return presenceSourceHookLive
	}
	if recentActivity {
		return presenceSourceRecentActivity
	}
	return ""
}
