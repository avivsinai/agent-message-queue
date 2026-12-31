//go:build linux

package cli

import (
	"context"
	"testing"
)

// Review finding: the platform probe must expose Linux's unavailable read fact.
func TestLinuxWakeHealthProbeIncludesUnavailableFact(t *testing.T) {
	decision := probeWakeHealthPlatformContext(context.Background(), "", "", wakeLockInspection{})
	if decision.Status != wakeHealthUnknown || decision.InputReadFact != "unavailable" {
		t.Fatalf("Linux health=%+v", decision)
	}
}
