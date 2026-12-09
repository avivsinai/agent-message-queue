//go:build !darwin && !linux

package cli

import "time"

// codexStartupHoldHint has nothing to report where coop exec cannot run.
func codexStartupHoldHint(string, string) (opsHint, bool) { return opsHint{}, false }

func inspectWakeHolds(string, string, time.Time, wakeHoldView) wakeHoldInspection {
	return wakeHoldInspection{}
}

func inspectOpsPiBridgeDelivery(string, string, time.Time) *wakeDoorbellDelivery {
	return nil
}
