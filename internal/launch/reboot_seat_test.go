package launch

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

const previousRebootBootID = "00000000-0000-0000-0000-000000000000"

func setGhosttyRebootHolder(t *testing.T, f *ghosttyRecoveryFixture, holderBoot *string, processStart string) {
	t.Helper()
	setGhosttyRebootHolderForSeat(t, f, "first", holderBoot, processStart)
}

func setGhosttyRebootHolderForSeat(t *testing.T, f *ghosttyRecoveryFixture, handle string, holderBoot *string, processStart string) {
	t.Helper()
	binding := f.binding(t)
	binding.BootID = previousRebootBootID
	writeGhosttyMissingSeatBinding(t, f.request, binding)
	ticket, err := LoadExecutionTicket(f.request.Root, handle)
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
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if holderBoot != nil && *holderBoot == "" {
		ticket.GhosttySeat.Holder.PID = 1 << 30
		raw, err := json.Marshal(ticket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.request.Root.WriteFileAtomic(executionDirectory, handle+".json", raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
}

func setGhosttyRebootBindingBoot(t *testing.T, f *ghosttyRecoveryFixture, boot string) {
	t.Helper()
	binding := f.binding(t)
	binding.BootID = boot
	writeGhosttyMissingSeatBinding(t, f.request, binding)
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

func TestRecoveryGenerationReconcilesEligibleLayout(t *testing.T) {
	for _, strictSubset := range []bool{false, true} {
		name := "single seat"
		handles := []string{"first"}
		if strictSubset {
			name = "strict subset"
			handles = append(handles, "second")
		}
		t.Run(name, func(t *testing.T) {
			previous := previousRebootBootID
			f := newGhosttyRecoveryFixture(t, handles...)
			for _, handle := range handles {
				setGhosttyRebootHolderForSeat(t, f, handle, &previous, "previous process start")
			}
			if strictSubset {
				f.closeSeatTerminal(t, "second")
			}
			f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
			f.request.ResumeOnly = true
			f.request.RecoveryGeneration = f.binding(t).LaunchNonce
			result, err := Reconcile(f.request)
			if err != nil || result.Outcome != OutcomeRecovered || result.AggregateCode != 0 || !slices.Equal(f.dispatched, handles) {
				t.Fatalf("delegated recovery = %+v, %v; dispatched=%v", result, err, f.dispatched)
			}
		})
	}
}

func TestRecoveryGenerationRecordsBootAfterPartialRetry(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first", "second")
	for _, handle := range []string{"first", "second"} {
		setGhosttyRebootHolderForSeat(t, f, handle, &previous, "previous process start")
	}
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	original := f.request.CheckSeatRuntime
	failSecond := true
	f.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if failSecond && ticket.Handle == "second" && state == SeatExited {
			return "", errors.New("second seat is not ready for recovery")
		}
		return original(ticket, state)
	}
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || !slices.Equal(f.dispatched, []string{"first"}) {
		t.Fatalf("partial delegated recovery = %+v, %v; dispatched=%v", result, err, f.dispatched)
	}
	if got := f.binding(t).BootID; got != previous {
		t.Fatalf("partial recovery advanced binding boot to %q, want %q", got, previous)
	}

	failSecond = false
	result, err = Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeRecovered || !slices.Equal(f.dispatched, []string{"first", "second"}) {
		t.Fatalf("retried delegated recovery = %+v, %v; dispatched=%v", result, err, f.dispatched)
	}
	binding := f.binding(t)
	if binding.BootID != current.BootID {
		t.Errorf("completed recovery binding boot = %q, want recovery boot %q", binding.BootID, current.BootID)
	}

	// A holder that later exits on recovery boot B must remain eligible on the
	// next boot. Before the transition, the binding still names boot A and skips it.
	ticket, err := LoadExecutionTicket(f.request.Root, "second")
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder.BootID = current.BootID
	ticket.GhosttySeat.Holder.ProcessStart = "exited on recovery boot"
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err = lease.LockHandles("second"); err != nil {
		t.Fatal(err)
	}
	if err = WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err = lease.Release(); err != nil {
		t.Fatal(err)
	}
	if offer, reason, _ := previousBootGhosttySeatRecovery(f.request.Root, binding); !offer || reason != "" {
		t.Errorf("recovery-boot holder eligibility = %v, %q; want eligible on the next boot", offer, reason)
	}

	// Closing the recovered layout on boot B is not a previous-boot absence and
	// must not authorize an ordinary create.
	f.closeSeatTerminal(t, "first")
	f.closeSeatTerminal(t, "second")
	if state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends); state.Status != "action_required" || state.Reason != "layout_absent_same_boot" {
		t.Errorf("same-boot close inspection = %+v, want layout_absent_same_boot", state)
		return
	}
	f.request.RecoveryGeneration = ""
	f.request.RebootGeneration = binding.LaunchNonce
	f.dispatched = nil
	windows := f.fake.windowCount()
	result, err = Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired {
		t.Errorf("same-boot close reconcile = %+v, %v; want refusal", result, err)
	}
	if f.fake.windowCount() != windows || len(f.dispatched) != 0 {
		t.Errorf("same-boot close recreated a layout: windows=%d dispatched=%v", f.fake.windowCount(), f.dispatched)
	}
}

func TestRecoveryGenerationRefusesAbsentLayoutWithoutCreate(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.closeSeatTerminal(t, "first")
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	windows := f.fake.windowCount()
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "previous_boot_layout_absent" {
		t.Fatalf("absent delegated recovery = %+v, %v", result, err)
	}
	if f.fake.windowCount() != windows || len(f.dispatched) != 0 {
		t.Fatalf("absent recovery created or restarted a seat: windows=%d dispatched=%v", f.fake.windowCount(), f.dispatched)
	}
}

func TestRecoveryGenerationRefusesJournalWithoutCreate(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	var saved LaunchJournal
	f.atSubmit = func(j LaunchJournal) { saved = j; f.acknowledge(t, j.GhosttySeat.Handle) }
	if result, err := Reconcile(f.request); err != nil || result.Outcome != OutcomeRecovered {
		t.Fatalf("prepare journal = %+v, %v", result, err)
	}
	lease, err := AcquireLease(f.request.Root, saved.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err = WriteJournal(f.request.Root, lease, saved); err != nil {
		t.Fatal(err)
	}
	if err = lease.Release(); err != nil {
		t.Fatal(err)
	}
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	f.dispatched = nil
	windows := f.fake.windowCount()
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "launch_journal_present" {
		t.Fatalf("journaled delegated recovery = %+v, %v", result, err)
	}
	if f.fake.windowCount() != windows || len(f.dispatched) != 0 {
		t.Fatalf("journaled recovery created or restarted a seat: windows=%d dispatched=%v", f.fake.windowCount(), f.dispatched)
	}
}

func TestRecoveryGenerationRejectsCurrentBootExitAtSeatLease(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	preflights := 0
	f.request.Preflight = func() error {
		preflights++
		if preflights != 2 {
			return nil
		}
		// The outer recovery preview has passed. A current-boot exit appears
		// while the per-seat lease is being acquired.
		ticket, err := LoadExecutionTicket(f.request.Root, "first")
		if err != nil {
			return err
		}
		ticket.GhosttySeat.Holder.BootID = current.BootID
		ticket.GhosttySeat.Holder.ProcessStart = "current-boot process start"
		raw, err := json.Marshal(ticket)
		if err != nil {
			return err
		}
		_, err = f.request.Root.WriteFileAtomic(executionDirectory, "first.json", raw, 0o600)
		return err
	}
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "layout_present" {
		t.Fatalf("raced recovery = %+v, %v; want current-boot refusal", result, err)
	}
	if len(f.dispatched) != 0 {
		t.Fatalf("current-boot exit dispatched a restart: %v", f.dispatched)
	}
}

func TestRecoveryGenerationRejectsChangedBinding(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = "superseded-generation"
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "binding_changed" {
		t.Fatalf("stale delegated recovery = %+v, %v; want binding_changed", result, err)
	}
	if len(f.dispatched) != 0 {
		t.Fatalf("stale binding dispatched a restart: %v", f.dispatched)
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
			if state.Status != "action_required" || state.Reason != "seat_recovery_unavailable" || !strings.Contains(state.Remedy, "recover_exited_seats") {
				t.Fatalf("InspectReboot() = %+v; want recovery-evidence refusal and relaunch remedy", state)
			}
		})
	}
}

func TestInspectRebootBootIDComparisonIgnoresCase(t *testing.T) {
	boot := "f1421125-ef57-4914-b4e9-4bf2d1d08950"
	upper := strings.ToUpper(boot)
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &upper, "previous process start")
	setGhosttyRebootBindingBoot(t, f, boot)
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "eligible" || state.Reason != RebootReasonPresentLayoutSeatRecovery {
		t.Fatalf("InspectReboot() = %+v; want case-insensitive boot match", state)
	}
}

func TestInspectRebootSameBootDoesNotOfferRecovery(t *testing.T) {
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &current.BootID, "previous process start")
	setGhosttyRebootBindingBoot(t, f, current.BootID)
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "skipped" || state.Reason != "layout_present" {
		t.Fatalf("InspectReboot() = %+v; want same-boot layout left alone", state)
	}
}

func TestInspectRebootOffersStrictSubsetRecovery(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first", "second")
	setGhosttyRebootHolderForSeat(t, f, "first", &previous, "previous process start")
	setGhosttyRebootHolderForSeat(t, f, "second", &previous, "previous process start")
	f.closeSeatTerminal(t, "second")
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "eligible" || state.Reason != RebootReasonPresentLayoutSeatRecovery {
		t.Fatalf("InspectReboot() = %+v; want strict-subset recovery", state)
	}
}

func TestInspectRebootRefusesUnverifiedHolder(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles("first"); err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder.PIDNamespace = "another namespace"
	if err := WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "action_required" || state.Reason != RebootReasonSeatRecoveryUnavailable {
		t.Fatalf("InspectReboot() = %+v; want unverified-holder refusal", state)
	}
}

func TestInspectRebootRefusesMixedBootStaleSeats(t *testing.T) {
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first", "second")
	setGhosttyRebootHolderForSeat(t, f, "first", &previous, "previous process start")
	setGhosttyRebootHolderForSeat(t, f, "second", &current.BootID, "previous process start")
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "action_required" || state.Reason != RebootReasonMixedBootStaleSeats || !strings.Contains(state.Remedy, "second") || !strings.Contains(state.Remedy, "amq session resume") {
		t.Fatalf("InspectReboot() = %+v; want mixed-boot refusal with named remedy", state)
	}
}
