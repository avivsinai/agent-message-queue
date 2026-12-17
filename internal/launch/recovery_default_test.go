//go:build darwin || linux

package launch

import (
	"slices"
	"testing"
)

// A mixed legacy layout recovers proven seats and stops on the first refused seat.
func TestRecoveryDefaultMixedLegacyLayoutRecoversOnlyProvenSeats(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "second")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	f.markSeatProcessExited(t, "first")
	f.markSeatProcessExited(t, "second")
	ticket, err := LoadExecutionTicket(f.request.Root, "second")
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder = nil
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("second"); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	f.closeSeatTerminal(t, "second")

	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.AggregateCode != 6 {
		t.Fatalf("mixed legacy recovery = %+v, %v", result, err)
	}
	if !slices.Equal(f.dispatched, []string{"first"}) || result.Agents[0].Code != 0 || result.Agents[0].RecoveredPane == "" ||
		result.Agents[1].Code != 6 || result.Agents[1].ConversationDisposition != DispositionActionRequired {
		t.Fatalf("mixed legacy rows = %+v, dispatched=%v", result.Agents, f.dispatched)
	}
}
