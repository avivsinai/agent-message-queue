package launch

import "testing"

// #2479: successful restart adoption must heal the hostname-only binding.
func TestReviewLegacyAdoption(t *testing.T) {
	old := currentMachineIdentity
	defer func() { currentMachineIdentity = old }()
	currentMachineIdentity = func() string { return "" }
	f := newRexRecoveryFixture(t, true, "first", "second")
	prior := f.binding(t).HostIdentity
	currentMachineIdentity = func() string { return "machine:019c5a10-75d8-7eef-8db7-4057000000a1" }
	f.restart(t, "", true)
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeRecovered {
		t.Fatalf("recovery %v %v %v", err, got.Outcome, got.Reason)
	}
	if now := f.binding(t).HostIdentity; now != currentMachineIdentity() {
		t.Fatalf("legacy=%q after successful recovery=%q", prior, now)
	}
}

// #2479: a legacy host-name binding that recovers an exited seat without an
// instance restart must be migrated to the machine identity under the lease,
// and the persisted record must stay machine-keyed after recovery.
func TestReviewLegacySeatRecoveryMigratesBinding(t *testing.T) {
	old := currentMachineIdentity
	defer func() { currentMachineIdentity = old }()
	currentMachineIdentity = func() string { return "" }
	f := newRexRecoveryFixture(t, true, "first", "second")
	prior := f.binding(t).HostIdentity
	if prior != "host.test" {
		t.Fatalf("pre-migration binding = %q, want host.test", prior)
	}
	// A seat exits while the machine identity becomes readable; no restart.
	f.exit(t, "first")
	currentMachineIdentity = func() string { return "machine:019c5a10-75d8-7eef-8db7-4057000000a1" }
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeRecovered {
		t.Fatalf("recovery %v %v %v", err, got.Outcome, got.Reason)
	}
	if now := f.binding(t).HostIdentity; now != currentMachineIdentity() {
		t.Fatalf("legacy=%q after seat recovery=%q", prior, now)
	}
}
