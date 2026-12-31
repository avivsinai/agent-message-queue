package launch

import (
	"errors"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

type ManagedExecState int

const (
	ManagedExecUnknown ManagedExecState = iota
	ManagedExecLive
	ManagedExecNotRunning
)

type ManagedExecObservation struct {
	State  ManagedExecState
	Reason string
}

// InspectManagedSeatExecHolder resolves and inspects the process that execs a
// managed seat. Recovery, doorbell reporting, and phone linking share this
// lookup while keeping their own policy decisions separate.
func InspectManagedSeatExecHolder(ticket ExecutionTicket, deliveryRootBase string, scan *harnessidentity.ExecCurrentScan) (HolderIdentity, ManagedExecObservation) {
	if holder := ticket.SeatExecHolder(); holder != nil {
		return *holder, inspectManagedExecHolder(*holder)
	}
	defaultTmux := ticket.Backend == LauncherTMux && !ticket.RecoverExitedSeat
	if !defaultTmux {
		return HolderIdentity{}, ManagedExecObservation{Reason: "seat has no recorded exec holder"}
	}
	return defaultTmuxExecHolder(ticket, deliveryRootBase, scan)
}

// LiveManagedSeatExecHolder returns ticket's exec holder only when it is
// positively proven live.
func LiveManagedSeatExecHolder(ticket ExecutionTicket, deliveryRootBase string) (HolderIdentity, error) {
	holder, observation := InspectManagedSeatExecHolder(ticket, deliveryRootBase, nil)
	if observation.State != ManagedExecLive {
		return HolderIdentity{}, errors.New(observation.Reason)
	}
	return holder, nil
}

// LiveSeatHolder loads handle's execution ticket under root and returns its
// proven live holder. It checks the processes recorded on the ticket first so
// non-recovering backends and stock harnesses with recorded provider/execution
// processes prove live, then falls back to LiveManagedSeatExecHolder.
func LiveSeatHolder(root *fsq.DeliveryRoot, handle string) (HolderIdentity, error) {
	if root == nil {
		return HolderIdentity{}, errors.New("session root is unavailable")
	}
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return HolderIdentity{}, err
	}
	for _, holder := range ticket.seatProcesses() {
		if state, _ := InspectHolder(holder); state == LeaseValid {
			return holder, nil
		}
	}
	return LiveManagedSeatExecHolder(ticket, root.Base())
}

// ExecRegistryCoversProvider reports which providers coop exec records.
func ExecRegistryCoversProvider(provider string) bool {
	switch provider {
	case ClaudeProvider, CodexProvider, AgyProvider:
		return true
	default:
		return false
	}
}

const execRegistryReadRemedy = "The record can belong to any project on this computer. Inspect it first: a record from a newer amq needs an amq upgrade. If no running session uses it, repair or move it, then retry."

// InspectRegisteredExecs finds the first live or unverified record for one of
// handles in this exact queue root. A stale record, another handle, or another
// root does not block recovery.
func InspectRegisteredExecs(root *fsq.DeliveryRoot, handles map[string]bool) (harnessidentity.ExecRecord, ManagedExecObservation, error) {
	return inspectRegisteredExecs(root, handles, false)
}

// InspectRegisteredExecsForReboot ignores an other-namespace record after a
// reboot only when its process is from another boot or is the ticket's own
// seat process. Close and current-boot recovery still refuse those records.
func InspectRegisteredExecsForReboot(root *fsq.DeliveryRoot, handles map[string]bool, sameBoot bool) (harnessidentity.ExecRecord, ManagedExecObservation, error) {
	return inspectRegisteredExecs(root, handles, !sameBoot)
}

func inspectRegisteredExecs(root *fsq.DeliveryRoot, handles map[string]bool, skipOtherNamespace bool) (harnessidentity.ExecRecord, ManagedExecObservation, error) {
	entries, err := harnessidentity.ExecListStrict()
	if err != nil {
		return harnessidentity.ExecRecord{}, ManagedExecObservation{}, fmt.Errorf("%w. %s", err, execRegistryReadRemedy)
	}
	rootID, err := route.TreeIdentityTokenInfo(root.FileInfo())
	if err != nil || rootID == "" {
		return harnessidentity.ExecRecord{}, ManagedExecObservation{}, errors.New("session identity is unavailable")
	}
	for _, entry := range entries {
		record := entry.Record
		if !handles[record.Me] {
			continue
		}
		if skipOtherNamespace && HolderFromOtherNamespace(record.Holder) &&
			(holderFromOtherBoot(record.Holder) || registeredExecIsTicketProcess(root, record)) {
			continue
		}
		observation := InspectRegisteredExec(record, rootID)
		if observation.State != ManagedExecNotRunning {
			return record, observation, nil
		}
	}
	return harnessidentity.ExecRecord{}, ManagedExecObservation{State: ManagedExecNotRunning}, nil
}

func registeredExecIsTicketProcess(root *fsq.DeliveryRoot, record harnessidentity.ExecRecord) bool {
	ticket, err := LoadExecutionTicket(root, record.Me)
	if err != nil {
		return false
	}
	for _, holder := range ticket.seatProcesses() {
		if sameProcessHolder(holder, record.Holder) {
			return true
		}
	}
	return false
}

// InspectRegisteredExec applies the shared queue-identity match and holder
// check used by close and same-boot recovery. A record for another root is not
// evidence about this seat.
func InspectRegisteredExec(record harnessidentity.ExecRecord, rootID string) ManagedExecObservation {
	if !fsq.SamePersistedTreeIdentity(rootID, record.RootID) {
		return ManagedExecObservation{State: ManagedExecNotRunning}
	}
	return inspectManagedExecHolder(record.Holder)
}

func inspectManagedExecHolder(holder HolderIdentity) ManagedExecObservation {
	state, reason := InspectHolder(holder)
	switch state {
	case LeaseValid:
		return ManagedExecObservation{State: ManagedExecLive}
	case LeaseMissing, LeaseStale:
		return ManagedExecObservation{State: ManagedExecNotRunning, Reason: reason}
	default:
		return ManagedExecObservation{Reason: reason}
	}
}

func defaultTmuxExecHolder(ticket ExecutionTicket, deliveryRootBase string, scan *harnessidentity.ExecCurrentScan) (HolderIdentity, ManagedExecObservation) {
	if ticket.ProviderProcess != nil {
		return *ticket.ProviderProcess, inspectManagedExecHolder(*ticket.ProviderProcess)
	}
	return InspectCurrentCoopExecHolder(ticket, deliveryRootBase, scan)
}

// InspectCurrentCoopExecHolder inspects the current coop-exec records of the
// ticket's handle in its session root, under any spelling of that root. It
// does not consult ticket-held processes. Other spellings are read from scan.
func InspectCurrentCoopExecHolder(ticket ExecutionTicket, deliveryRootBase string, scan *harnessidentity.ExecCurrentScan) (HolderIdentity, ManagedExecObservation) {
	rootID := ticket.SessionIdentity
	if rootID == "" {
		var err error
		rootID, err = fsq.StableTreeIdentity(ticket.SessionRoot)
		if err != nil || rootID == "" {
			return HolderIdentity{}, ManagedExecObservation{Reason: fmt.Sprintf("session identity unavailable for %s", ticket.Handle)}
		}
	}
	selectors := harnessidentity.ExecCurrentRootSelectors(ticket.SessionRoot, rootID, []string{ticket.Handle}, deliveryRootBase)
	entries, err := harnessidentity.ExecListCurrentFor(selectors)
	if err != nil {
		return HolderIdentity{}, ManagedExecObservation{Reason: "current coop-exec records are unreadable"}
	}
	if holder, observation := inspectCurrentExecEntries(entries); observation.State == ManagedExecLive {
		return holder, observation
	}
	// A seat started through another spelling of its root, such as a
	// symlink, has its current marker under that spelling. The same handle
	// and directory identity is the same seat under any spelling.
	entries, err = scan.SameTree(rootID, ticket.Handle)
	if err != nil {
		return HolderIdentity{}, ManagedExecObservation{Reason: "current coop-exec records are unreadable"}
	}
	if holder, observation := inspectCurrentExecEntries(entries); observation.State != ManagedExecNotRunning {
		return holder, observation
	}
	return HolderIdentity{}, ManagedExecObservation{State: ManagedExecNotRunning, Reason: fmt.Sprintf("seat %s has no verified live exec identity", ticket.Handle)}
}

// inspectCurrentExecEntries returns the first live current holder. Without
// one, it returns the first live but unverified holder as unknown, so such a
// record never hides a live one. Not running means every record names an
// ended process.
func inspectCurrentExecEntries(entries []harnessidentity.ExecEntry) (HolderIdentity, ManagedExecObservation) {
	holder, observation := HolderIdentity{}, ManagedExecObservation{State: ManagedExecNotRunning}
	for _, entry := range entries {
		if !entry.Current {
			continue
		}
		current := inspectManagedExecHolder(entry.Record.Holder)
		switch {
		case current.State == ManagedExecLive:
			return entry.Record.Holder, current
		case current.State == ManagedExecUnknown && observation.State == ManagedExecNotRunning:
			holder, observation = entry.Record.Holder, current
		}
	}
	return holder, observation
}
