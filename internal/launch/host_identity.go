package launch

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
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

// hostIdentityValue is the current host identity evidence used for comparison.
// It keeps the machine identity and the host name as distinct sources: a
// machine-keyed record compares only to the machine identity, and a host-name
// record compares only to the host name. The two never substitute for each
// other.
type hostIdentityValue struct {
	// machine is "machine:<id>" when a stable machine identity is readable,
	// else "".
	machine string
	// hostname is the raw network-derived host name, or "" when unresolved.
	hostname string
}

// currentHostIdentity builds the current host identity evidence from the host
// name the backend resolved, plus the stable machine identity when readable.
func currentHostIdentity(hostname string) hostIdentityValue {
	return hostIdentityValue{machine: currentMachineIdentity(), hostname: hostname}
}

// identity is what a new binding records: "machine:<id>" when a stable machine
// identity is readable, else the host name.
func (h hostIdentityValue) identity() string {
	if h.machine != "" {
		return h.machine
	}
	return h.hostname
}

// comparison is the result of comparing a recorded host identity to the
// current host identity evidence.
type comparison int

const (
	// identityUnknown means the evidence cannot decide same-machine: an empty
	// record, or the source the record needs is unreadable. Unknown is never
	// treated as a match; callers refuse with a typed reason.
	identityUnknown comparison = iota
	// identityMatch means the record provably refers to this machine.
	identityMatch
	// identityForeign means the record provably refers to another machine.
	identityForeign
)

// compareHostIdentity compares a recorded HostIdentity to the current host
// identity evidence. This is the single comparison every call site uses.
//
//   - "machine:X" compares only to the current machine identity. An
//     unreadable current machine identity is unknown, never a match.
//   - A host-name record compares only to the current host name. An unresolved
//     current host name is unknown.
//   - An empty record is unknown.
func compareHostIdentity(recorded string, current hostIdentityValue) comparison {
	switch {
	case recorded == "":
		return identityUnknown
	case strings.HasPrefix(recorded, machineIdentityPrefix):
		if current.machine == "" {
			return identityUnknown
		}
		if recorded == current.machine {
			return identityMatch
		}
		return identityForeign
	default:
		if current.hostname == "" {
			return identityUnknown
		}
		if recorded == current.hostname {
			return identityMatch
		}
		return identityForeign
	}
}

// foreignBindingEvidence names the recorded and the current identity that
// differed so a refusal identifies both machines. It is only called with two
// non-empty identities that actually differ, so it never reports "X does not
// match X".
func foreignBindingEvidence(recorded, current string) string {
	return "recorded host identity " + strconv.Quote(recorded) +
		" differs from current host identity " + strconv.Quote(current)
}

// withHostIdentityEvidence appends the host-identity mismatch to any evidence
// the bound-layout inspection already produced, so the foreign_binding refusal
// names both identities without discarding the per-seat detail.
func withHostIdentityEvidence(existing, recorded, current string) string {
	if recorded == "" || current == "" || recorded == current {
		return existing
	}
	detail := foreignBindingEvidence(recorded, current)
	if strings.TrimSpace(existing) == "" {
		return detail
	}
	return detail + "; " + existing
}

// hostOwner says which host a record names when that host is not proven to be
// this one.
func hostOwner(subject, recorded string, host hostIdentityValue) string {
	if compareHostIdentity(recorded, host) == identityForeign {
		return fmt.Sprintf("%s belongs to another host (recorded as %q)", subject, recorded)
	}
	return fmt.Sprintf("%s is recorded for host %q, and AMQ cannot confirm that this is that host", subject, recorded)
}

// hostIdentityOr is the host that the launcher reports. A launcher that does
// not answer reports none; requested, the host of the launch request, stands in.
func (d DetectResult) hostIdentityOr(requested string) hostIdentityValue {
	if host := d.hostIdentity(); host != (hostIdentityValue{}) {
		return host
	}
	return DetectResult{HostIdentity: requested}.hostIdentity()
}

// foreignBindingRemedy names what the binding records differently from here and
// the command that starts the team here. instance is the terminal server that
// answers now, or "" when none does. rebind says that the caller already gave
// --rebind and had no terminal to confirm it in.
func foreignBindingRemedy(session string, binding BindingRecord, host hostIdentityValue, instance, launcher string, rebind bool) string {
	owner := hostOwner("this session", binding.HostIdentity, host)
	if compareHostIdentity(binding.HostIdentity, host) == identityMatch {
		switch instance {
		case binding.InstanceIdentity:
			// Only the request names another host: a rebind would leave the
			// team that this host still holds.
			return ""
		case "":
			owner = binding.Backend + ", which holds this session, does not answer on this host"
		default:
			owner = fmt.Sprintf("the %s server of this session was restarted or replaced on this host (recorded as %q, now %q)", binding.Backend, binding.InstanceIdentity, instance)
		}
	}
	if rebind {
		return owner + "; --rebind asks for a confirmation and needs a terminal: only when the team no longer runs there, run the same command in a terminal, without --json"
	}
	return owner + "; only when the team no longer runs there, start it here from a terminal in its project (when it asks for the old resource disposition, answer leave): " +
		commandLine("", nil, []string{"amq", "launch", "--session", session, "--launcher", launcher, "--rebind", "--resume-only"})
}

// foreignJournalRemedy is the way back from an unfinished launch of another
// host. A rebind does not settle it, because the journal is read first.
func foreignJournalRemedy(root, recorded, requested string) string {
	return hostOwner("the unfinished launch of this session", recorded, DetectResult{HostIdentity: requested}.hostIdentity()) +
		"; only when the team no longer runs there, remove the record of that launch and launch again: " +
		commandLine("", nil, []string{"amq", "cleanup", "--launch-journal", "--root", root})
}

// RequestHostIdentity is the host identity a launch request carries. It is the
// stable machine identity when readable, else the raw host name, so the request
// and the binding it produces are keyed the same way and a host-name change
// does not make a same-machine request look foreign.
func RequestHostIdentity(hostname string) string {
	return currentHostIdentity(hostname).identity()
}

// HostComparison is the exported result of comparing two host identities.
type HostComparison int

const (
	// HostUnknown means the evidence cannot decide same-machine (an empty
	// record, or the source the record needs is unreadable). Unknown is never
	// a match; callers refuse with a typed reason.
	HostUnknown HostComparison = iota
	// HostMatch means the two identities provably refer to the same machine.
	HostMatch
	// HostForeign means the two identities provably refer to different
	// machines.
	HostForeign
)

// CompareHostIdentity compares a recorded host identity to the current host
// identity evidence for other packages (e.g. journal/seat tooling) that must
// apply the exact same rule as launch reconciliation:
//
//   - "machine:X" compares only to the current machine identity.
//   - A host-name record compares only to the current host name.
//   - Empty or unreadable evidence is HostUnknown, never HostMatch.
//
// currentHostname is the current raw host name; the current machine identity is
// read from internal/machineid.
func CompareHostIdentity(recorded, currentHostname string) HostComparison {
	switch compareHostIdentity(recorded, currentHostIdentity(currentHostname)) {
	case identityMatch:
		return HostMatch
	case identityForeign:
		return HostForeign
	default:
		return HostUnknown
	}
}

// migrateLegacyBindingToMachine heals a legacy host-name binding to the
// verified current machine identity on a non-adoption recovery path, before
// the baseline is frozen for a seat or join intent. It runs under the launch
// lease after the caller has proven: no existing journal, the on-disk binding
// is unchanged, and the binding plus an explicit request identity both match
// the same backend detection. Only HostIdentity changes; generation and
// resources are preserved. The persisted record is returned and must be used
// everywhere afterward, so the journal baseline, dispatch, and publication all
// compare the same machine-keyed record. A write error fails closed.
//
// It is a no-op (returning the input unchanged) when no machine identity is
// readable or the binding is already machine-keyed.
func migrateLegacyBindingToMachine(root *fsq.DeliveryRoot, lease *Lease, base BindingRecord, detect DetectResult) (BindingRecord, error) {
	if detect.HostIdentity == "" || base.HostIdentity == detect.HostIdentity {
		return base, nil
	}
	migrated := base
	migrated.HostIdentity = detect.HostIdentity
	if err := WriteBinding(root, lease, migrated); err != nil {
		return BindingRecord{}, err
	}
	return LoadBinding(root)
}
