package launch

import (
	"strings"
	"testing"
)

// TestInspectHolderOtherNamespaceBootID is agent-message-queue-mosy: a lease
// recorded inside a container can stay unverified after the container is
// recreated on the same project folder, because InspectHolder compared the pid
// namespace before the boot id. A different boot id proves the recorded process
// is gone in any pid namespace, so it must be LeaseStale. The same boot with
// another namespace stays unverified and names the namespace as the cause; a
// live seat in another namespace is never reported as gone.
func TestInspectHolderOtherNamespaceBootID(t *testing.T) {
	// A namespace that differs from this process's, whatever it is.
	otherNS := pidNamespace() + "-other"
	const (
		bootA = "11111111-1111-4111-8111-111111111111"
		bootB = "22222222-2222-4222-8222-222222222222"
	)

	cases := []struct {
		name       string
		holder     HolderIdentity
		wantState  LeaseState
		wantReason string
	}{
		{
			name: "different boot id in another namespace is stale",
			holder: HolderIdentity{
				PID: 12345, ProcessStart: "start", BootID: bootA, PIDNamespace: otherNS,
			},
			wantState:  LeaseStale,
			wantReason: "boot id mismatch",
		},
		{
			name: "same boot in another namespace stays unverified and names the namespace",
			holder: HolderIdentity{
				PID: 12345, ProcessStart: "start", BootID: bootA, PIDNamespace: otherNS,
			},
			wantState:  LeaseUnverified,
			wantReason: "namespace",
		},
	}

	// Pin the live process the holder is compared against: running, bootA.
	// The different-boot case records bootB against this live bootA process;
	// the same-boot case records bootA. Both are in another namespace.
	origInspect := inspectProcess
	t.Cleanup(func() { inspectProcess = origInspect })

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorded := tc.holder
			liveBoot := bootA
			if tc.wantState == LeaseStale {
				// Recorded boot differs from the live boot: prove gone.
				recorded.BootID = bootB
			}
			inspectProcess = func(pid int) processInfo {
				return processInfo{PID: pid, Running: true, StartToken: "start", BootID: liveBoot}
			}
			state, reason := InspectHolder(recorded)
			if state != tc.wantState {
				t.Fatalf("InspectHolder state = %q (%s), want %q", state, reason, tc.wantState)
			}
			if !strings.Contains(reason, tc.wantReason) {
				t.Fatalf("InspectHolder reason = %q, want it to name %q", reason, tc.wantReason)
			}
		})
	}
}
