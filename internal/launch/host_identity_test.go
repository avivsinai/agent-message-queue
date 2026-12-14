package launch

import (
	"strings"
	"testing"
)

// Issue #2474: a laptop whose host name changes with its network must keep its
// own layout. The binding records the stable machine identity, so a host-name
// change between launches is not a foreign_binding.
func TestRexLaunchRecoversWhenHostnameChanges(t *testing.T) {
	old := currentMachineIdentity
	currentMachineIdentity = func() string { return machineIdentityPrefix + "019c5a10-75d8-7eef-8db7-4057000000a1" }
	t.Cleanup(func() { currentMachineIdentity = old })

	f := newRexRecoveryFixture(t, true, "first", "second")
	if got := f.binding(t).HostIdentity; got != machineIdentityPrefix+"019c5a10-75d8-7eef-8db7-4057000000a1" {
		t.Fatalf("first launch binding HostIdentity = %q, want machine identity", got)
	}

	// The network-derived host name changes; the machine identity does not.
	hostname := "host.test"
	f.backend.hostname = func() (string, error) { return hostname, nil }
	hostname = "new-network.example"
	f.restart(t, "", true)

	got, err := Reconcile(f.request)
	if err != nil {
		t.Fatalf("second launch after host-name change: %v", err)
	}
	if got.AggregateCode != 0 {
		t.Fatalf("second launch exit = %d (%s), want 0: %+v", got.AggregateCode, got.Reason, got)
	}
	if got.Reason == "foreign_binding" || got.Outcome == OutcomeActionRequired {
		t.Fatalf("host-name change produced %s/%s, want recovery", got.Outcome, got.Reason)
	}
	if got.Outcome != OutcomeRecovered {
		t.Fatalf("second launch outcome = %s, want %s", got.Outcome, OutcomeRecovered)
	}
}

// Issue #2474: a foreign_binding refusal must name both the recorded and the
// current host identity so the two machines are identifiable.
func TestForeignBindingEvidenceNamesBothIdentities(t *testing.T) {
	old := currentMachineIdentity
	currentMachineIdentity = func() string { return machineIdentityPrefix + "current-machine" }
	t.Cleanup(func() { currentMachineIdentity = old })

	got := foreignBindingEvidence(machineIdentityPrefix+"recorded-machine", currentMachineIdentity())
	for _, want := range []string{"recorded-machine", "current-machine"} {
		if !strings.Contains(got, want) {
			t.Fatalf("foreign_binding evidence %q does not name %q", got, want)
		}
	}
}

// Legacy-upgrade row (codex review_heal_test.go): a binding recorded as a bare
// host name before machine identities existed reconciles while the host name is
// unchanged, and the next successful binding write heals it to machine form.
func TestRexLegacyHostnameBindingHealsToMachineIdentity(t *testing.T) {
	old := currentMachineIdentity
	t.Cleanup(func() { currentMachineIdentity = old })

	// First launch predates machine identities: no stable identity is readable,
	// so the binding records the bare host name.
	currentMachineIdentity = func() string { return "" }
	f := newRexRecoveryFixture(t, true, "first", "second")
	if got := f.binding(t).HostIdentity; got != "host.test" {
		t.Fatalf("legacy binding HostIdentity = %q, want host.test", got)
	}

	// The machine gains a stable identity; the host name is unchanged. The
	// legacy host-name binding still matches this machine, so it reconciles
	// rather than reporting foreign_binding.
	currentMachineIdentity = func() string { return machineIdentityPrefix + "019c5a10-75d8-7eef-8db7-4057000000a1" }
	got, err := Reconcile(f.request)
	if err != nil {
		t.Fatalf("legacy binding reconcile: %v", err)
	}
	if got.AggregateCode != 0 || got.Reason == "foreign_binding" {
		t.Fatalf("legacy host-name binding gave %d/%s, want same-machine recovery: %+v", got.AggregateCode, got.Reason, got)
	}
}

// Issue #2474: a binding keyed to a different machine identity is refused as
// foreign_binding, and the refusal names both the recorded and current machine.
func TestRexForeignMachineBindingRefuses(t *testing.T) {
	old := currentMachineIdentity
	currentMachineIdentity = func() string { return machineIdentityPrefix + "machine-a" }
	t.Cleanup(func() { currentMachineIdentity = old })

	f := newRexRecoveryFixture(t, true, "first", "second")
	if got := f.binding(t).HostIdentity; got != machineIdentityPrefix+"machine-a" {
		t.Fatalf("binding HostIdentity = %q, want machine:a", got)
	}

	// The same layout is presented on a different machine.
	currentMachineIdentity = func() string { return machineIdentityPrefix + "machine-b" }
	got, err := Reconcile(f.request)
	if err != nil {
		t.Fatalf("foreign machine reconcile: %v", err)
	}
	if got.AggregateCode != 6 || got.Reason != "foreign_binding" {
		t.Fatalf("foreign machine gave %d/%s, want 6/foreign_binding: %+v", got.AggregateCode, got.Reason, got)
	}
	for _, want := range []string{"machine-a", "machine-b"} {
		if !strings.Contains(got.Evidence, want) {
			t.Fatalf("foreign_binding evidence %q does not name %q", got.Evidence, want)
		}
	}
	if strings.Contains(got.Evidence, `"machine-a" differs from current host identity "machine-a"`) {
		t.Fatalf("refusal reports identical identities: %q", got.Evidence)
	}
}
