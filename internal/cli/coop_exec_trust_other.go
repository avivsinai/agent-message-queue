//go:build !darwin && !linux

package cli

import "time"

// codexStartupHoldHint has nothing to report where coop exec cannot run.
func codexStartupHoldHint(string, string) (opsHint, bool) { return opsHint{}, false }

func inspectWakeStartupHold(string, string, time.Time) *wakeStartupHoldStatus { return nil }
