//go:build darwin || linux

package cli

import (
	"os"
	"testing"
)

// The same delay as in TestWakePiBridgeUrgentSteerGoesWithTheClaim, when the
// maintenance tick is the first to see the claim.
func TestWakePiBridgeUrgentSteerGoesWithAClaimSeenByMaintenance(t *testing.T) {
	h := newWakePiBridgeHarness(t)
	request := wakePiBridgeClaimedUrgentMail(t, h)
	h.advance(wakeDialogRecheck / 2)
	l := &wakeLoop{cfg: *h.cfg, preconditionCheck: func(*wakeConfig) error { return nil }}
	defer l.stopTimers()
	if err := l.maintain(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(request); err != nil {
		t.Fatalf("the maintenance tick recorded the claim without the ask for the urgent line: %v", err)
	}
}
