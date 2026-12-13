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
