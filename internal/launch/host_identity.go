package launch

import (
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/machineid"
)

// machineIdentityPrefix marks a HostIdentity recorded from the stable machine
// identity (internal/machineid) rather than the network-derived host name. On
// macOS the host name drifts with the network, so a binding keyed only on the
// host name would refuse its own layout after a network change.
const machineIdentityPrefix = "machine:"

// currentMachineIdentity returns the stable machine identity in binding form,
// or "" when no stable identity is readable. Overridable for tests.
var currentMachineIdentity = func() string {
	if id := machineid.ID(); id != "" {
		return machineIdentityPrefix + id
	}
	return ""
}

// hostIdentityValue is the current host identity used for binding comparison.
// It carries the stable machine identity when available and the raw host name
// so a legacy binding recorded before machine identities still reconciles.
type hostIdentityValue struct {
	// identity is what a new binding records: "machine:<id>" when a stable
	// machine identity is readable, else the host name.
	identity string
	// hostname is the raw network-derived host name, kept only to compare
	// against legacy bindings that predate machine identities.
	hostname string
}

// currentHostIdentity builds the current host identity from the host name the
// backend resolved. When a stable machine identity is available the recorded
// identity is "machine:<id>"; otherwise it is the host name as before.
func currentHostIdentity(hostname string) hostIdentityValue {
	if machine := currentMachineIdentity(); machine != "" {
		return hostIdentityValue{identity: machine, hostname: hostname}
	}
	return hostIdentityValue{identity: hostname, hostname: hostname}
}

// foreign reports whether a binding's recorded HostIdentity belongs to a
// different machine than this one.
//
//   - A "machine:" binding compares only to the current machine identity. It
//     is decisive in both directions and never falls back to the host name.
//   - A plain (legacy host name) binding compares to the current host name as
//     before. When the current identity is machine-keyed and the host names
//     match, the layout is not foreign and the next binding write records the
//     machine identity, so the layout heals on its next successful launch.
func (h hostIdentityValue) foreign(recorded string) bool {
	if recorded == "" || h.identity == "" {
		// No decisive evidence either way is not a foreign determination here;
		// callers that require a non-empty identity check it separately.
		return false
	}
	if strings.HasPrefix(recorded, machineIdentityPrefix) {
		return recorded != h.identity
	}
	if strings.HasPrefix(h.identity, machineIdentityPrefix) {
		// Current identity is machine-keyed but the binding predates it:
		// compare host names so an unchanged network name still matches.
		return recorded != h.hostname
	}
	return recorded != h.identity
}

// String returns the identity a new binding records.
func (h hostIdentityValue) String() string { return h.identity }

// foreignBindingEvidence names the recorded and the current host identity
// (both raw values) so a foreign_binding refusal shows what differed. A
// host-name-only mismatch on a machine-keyed current identity says so.
func foreignBindingEvidence(recorded, current string) string {
	return "recorded host identity " + strconv.Quote(recorded) +
		" does not match current host identity " + strconv.Quote(current)
}

// withHostIdentityEvidence appends the host-identity mismatch to any evidence
// the bound-layout inspection already produced, so the foreign_binding refusal
// names both identities without discarding the per-seat detail.
func withHostIdentityEvidence(existing, recorded, current string) string {
	detail := foreignBindingEvidence(recorded, current)
	if strings.TrimSpace(existing) == "" {
		return detail
	}
	return detail + "; " + existing
}
