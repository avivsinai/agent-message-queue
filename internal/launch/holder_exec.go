package launch

import (
	"errors"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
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
func InspectManagedSeatExecHolder(ticket ExecutionTicket) (HolderIdentity, ManagedExecObservation) {
	if holder := ticket.SeatExecHolder(); holder != nil {
		observation := inspectManagedExecHolder(*holder)
		if observation.State != ManagedExecNotRunning || ticket.Backend != LauncherTMux {
			return *holder, observation
		}
		// A stale ticket holder does not prove that a hand-restarted coop seat exited.
		ticket.ProviderProcess = nil
		if currentHolder, currentObservation := defaultTmuxExecHolder(ticket); currentObservation.State != ManagedExecNotRunning {
			return currentHolder, currentObservation
		}
		return *holder, observation
	}
	defaultTmux := ticket.Backend == LauncherTMux && !ticket.RecoverExitedSeat
	if !defaultTmux {
		return HolderIdentity{}, ManagedExecObservation{Reason: "seat has no recorded exec holder"}
	}
	return defaultTmuxExecHolder(ticket)
}

// LiveManagedSeatExecHolder returns ticket's exec holder only when it is
// positively proven live.
func LiveManagedSeatExecHolder(ticket ExecutionTicket) (HolderIdentity, error) {
	holder, observation := InspectManagedSeatExecHolder(ticket)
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
	return LiveManagedSeatExecHolder(ticket)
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

func defaultTmuxExecHolder(ticket ExecutionTicket) (HolderIdentity, ManagedExecObservation) {
	if ticket.ProviderProcess != nil {
		return *ticket.ProviderProcess, inspectManagedExecHolder(*ticket.ProviderProcess)
	}
	rootID := ticket.SessionIdentity
	if rootID == "" {
		var err error
		rootID, err = fsq.StableTreeIdentity(ticket.SessionRoot)
		if err != nil || rootID == "" {
			return HolderIdentity{}, ManagedExecObservation{Reason: fmt.Sprintf("session identity unavailable for %s", ticket.Handle)}
		}
	}
	entries, err := harnessidentity.ExecList()
	if err != nil {
		return HolderIdentity{}, ManagedExecObservation{Reason: err.Error()}
	}
	for _, entry := range entries {
		if !entry.Current {
			continue
		}
		rec := entry.Record
		if rec.Me != ticket.Handle || !fsq.SamePersistedTreeIdentity(rootID, rec.RootID) {
			continue
		}
		observation := inspectManagedExecHolder(rec.Holder)
		if observation.State == ManagedExecNotRunning {
			continue
		}
		// A matching live but unverified process is unknown, not gone.
		return rec.Holder, observation
	}
	return HolderIdentity{}, ManagedExecObservation{State: ManagedExecNotRunning, Reason: fmt.Sprintf("seat %s has no verified live exec identity", ticket.Handle)}
}
