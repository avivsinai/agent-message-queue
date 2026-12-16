package launch

import (
	"encoding/json"
	"testing"
)

const previousRebootBootID = "00000000-0000-0000-0000-000000000000"

func setGhosttyRebootHolder(t *testing.T, f *ghosttyRecoveryFixture, holderBoot *string, processStart string) {
	t.Helper()
	binding := f.binding(t)
	binding.BootID = previousRebootBootID
	writeGhosttyMissingSeatBinding(t, f.request, binding)
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	if holderBoot == nil {
		ticket.GhosttySeat.Holder = nil
	} else {
		ticket.GhosttySeat.Holder.BootID = *holderBoot
		ticket.GhosttySeat.Holder.ProcessStart = processStart
	}
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles("first"); err != nil {
		t.Fatal(err)
	}
	if holderBoot != nil && *holderBoot == "" {
		raw, err := json.Marshal(ticket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.request.Root.WriteFileAtomic(executionDirectory, "first.json", raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
}

func TestInspectRebootOffersOnlyPreviousBootSeatRecovery(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "eligible" || state.Reason != "present_layout_seat_recovery" {
		t.Fatalf("InspectReboot() = %+v; want previous-boot seat recovery", state)
	}
}

func TestPreviousBootRecoveryReconcilesOnce(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	if state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends); state.Reason != RebootReasonPresentLayoutSeatRecovery {
		t.Fatalf("initial InspectReboot() = %+v", state)
	}
	f.request.ResumeOnly = true
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeRecovered || result.AggregateCode != 0 {
		t.Fatalf("Reconcile() = %+v, %v", result, err)
	}
	if state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends); state.Status != "skipped" || state.Reason != "layout_present" {
		t.Fatalf("second InspectReboot() = %+v; want no repeated recovery", state)
	}
}

func TestInspectRebootSkipsHolderFromCurrentBoot(t *testing.T) {
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &current.BootID, "previous process start")
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "skipped" || state.Reason != "layout_present" {
		t.Fatalf("InspectReboot() = %+v; want current-boot holder left alone", state)
	}
}

func TestInspectRebootRefusesLegacyRecoveryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		holderBoot *string
	}{
		{name: "empty boot id", holderBoot: new(string)},
		{name: "missing holder", holderBoot: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGhosttyRecoveryFixture(t, "first")
			setGhosttyRebootHolder(t, f, tc.holderBoot, "previous process start")
			state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
			if state.Status != "action_required" || state.Reason != "seat_recovery_unavailable" {
				t.Fatalf("InspectReboot() = %+v; want named recovery refusal", state)
			}
		})
	}
}
