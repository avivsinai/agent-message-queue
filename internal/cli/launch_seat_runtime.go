package cli

import (
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/pi"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

// checkManagedSeatRuntime joins the wake and provider's independent reports
// to the exact exec for managed launch resume and neighbor checks.
func checkManagedSeatRuntime(ticket launch.ExecutionTicket, state launch.SeatRuntimeState) (string, error) {
	if state == launch.SeatExited && ticket.Provider == launch.CodexProvider && launch.ResumeProofSupported(ticket) {
		if err := proveCodexExited(ticket); err != nil {
			return "", fmt.Errorf("%w for codex: %v", launch.ErrResumeProofUnavailable, err)
		}
	}
	// Only the exited target needs a prior report. The bridge creates its
	// directory before writing the first heartbeat, so it can be empty.
	if state == launch.SeatExited && ticket.Provider == launch.PiProvider &&
		!pi.ReportedSession(ticket.SessionRoot, ticket.Handle, ticket.ConversationID) {
		notice := launch.PiBridgeNotice(ticket.SessionRoot, ticket.Handle)
		if notice == "" {
			notice = "AMQ Pi bridge has no report for the saved conversation; "
		}
		return "", errors.New(notice + launch.PiBridgeRemedy(cliVersion))
	}
	return checkSeatRuntime(ticket, state, true)
}

// checkFreshSeatRuntime verifies holder and wake evidence for fresh seat
// operations (amq launch seat replace/remove) without requiring saved-
// conversation resume proof.
func checkFreshSeatRuntime(ticket launch.ExecutionTicket, state launch.SeatRuntimeState) (string, error) {
	return checkSeatRuntime(ticket, state, false)
}

func checkSeatRuntime(ticket launch.ExecutionTicket, state launch.SeatRuntimeState, verifyResumedConversation bool) (string, error) {
	exited := state == launch.SeatExited || state == launch.SeatWaiting
	resumingReplacement := verifyResumedConversation && state == launch.SeatReplacement
	defaultTmux := ticket.Backend == launch.LauncherTMux && !ticket.RecoverExitedSeat
	if resumingReplacement && !defaultTmux && !launch.ResumeProofSupported(ticket) {
		return "", fmt.Errorf("runtime conversation evidence unavailable for %s", ticket.Provider)
	}
	root, handle := ticket.SessionRoot, ticket.Handle
	holder := ticket.SeatExecHolder()
	if holder == nil {
		if exited {
			return checkDefaultTmuxExitedRuntime(ticket)
		}
		if !defaultTmux {
			return "", fmt.Errorf("seat has no recorded exec holder")
		}
		resolved, err := liveManagedSeatExecHolder(ticket)
		if err != nil {
			return "", err
		}
		holder = &resolved
	}
	exec := *holder
	observation := inspectWakeLock(root, handle)
	if exited && !observation.Exists && observation.Status == wakeLockMissing {
		return "", nil
	}
	wake := ""
	wakeDisabled := !exited && (defaultTmux || !verifyResumedConversation) && ticket.Execution != nil && ticket.Execution.WakeMode == "disabled"
	if wakeDisabled {
		if observation.Exists || observation.Status != wakeLockMissing {
			return "", fmt.Errorf("unexpected wake lock while wake is disabled; inspect amq wake check --me %s", handle)
		}
		wake = "disabled"
	} else {
		lock := observation.Lock
		owner := lock.Owner
		if owner == nil && lock.ResumeSchema == wakelock.ResumeSchemaV2 {
			owner = lock.ResumeOwner
		}
		if owner == nil || wakelock.ValidateAuthoritativeOwner(*owner) != nil || owner.PID != exec.PID || owner.ProcessStart != exec.ProcessStart || launch.CompareBootID(owner.BootID, exec.BootID) != launch.BootIDMatch || lock.Agent != handle || lock.Generation == "" {
			return "", fmt.Errorf("wake owner does not match the recorded exec; inspect amq wake check --me %s", handle)
		}
		// Linux wake locks lack a PID namespace. A live process tree can prove
		// ownership there, but that evidence disappears when the exec exits.
		// Darwin has one PID space, so a positively stale matching lock suffices.
		if exited {
			if runtime.GOOS == "darwin" && wakeLockStaleFromProcessExamination(observation) {
				return "", nil
			}
			return "", fmt.Errorf("previous wake is %s; inspect amq wake check --me %s", observation.Status, handle)
		}
		if observation.Status != wakeLockValid || !observation.IdentityConfirmed || !observation.Process.Running {
			return "", fmt.Errorf("matching wake is not live")
		}
		if runtime.GOOS == "linux" && !launch.ProcessRunsUnder(lock.PID, exec) {
			return "", fmt.Errorf("wake process cannot be tied to the exec in this PID namespace")
		}
		wake = fmt.Sprintf("%s/%d/%s", lock.Generation, lock.PID, lock.ProcessStart)
	}
	// A neighbor or fresh seat replacement verifies holder and wake evidence.
	// Only a resumed replacement must establish that it resumed the requested ID;
	// fresh replacements have no prior conversation ID to resume.
	if !resumingReplacement || (defaultTmux && (ticket.ConversationID == "" || !launch.ResumeProofSupported(ticket))) {
		return wake, nil
	}
	var id string
	switch ticket.Provider {
	case launch.PiProvider:
		now := time.Now()
		report := pi.LiveSessionReport(root, handle, now)
		reporter, err := launch.HolderOf(report.PID)
		started, startErr := launch.ProcessStartTime(reporter)
		if err == nil && startErr == nil && !report.At.Before(started) && !report.At.After(now) && launch.ProcessRunsUnder(report.PID, exec) {
			id = report.SessionID
		}
	case launch.ClaudeProvider:
		start, err := launch.ProcessStartUnix(exec)
		if err == nil {
			id = (conversationSources{claudeDir: claudeConfigDir()}).claudeSessionID(harnessidentity.ExecRecord{Holder: exec, StartUnix: start})
		}
	case launch.CodexProvider:
		confirmed, err := proveCodexReplacement(ticket)
		if err == nil {
			id = confirmed
		}
	}
	if id == "" || id != ticket.ConversationID {
		return "", fmt.Errorf("running provider has not confirmed saved conversation %s", ticket.ConversationID)
	}
	return wake, nil
}

func ticketRootIdentity(ticket launch.ExecutionTicket) (string, error) {
	if ticket.SessionIdentity != "" {
		return ticket.SessionIdentity, nil
	}
	return fsq.StableTreeIdentity(ticket.SessionRoot)
}

func checkDefaultTmuxExitedRuntime(ticket launch.ExecutionTicket) (string, error) {
	rootID, err := ticketRootIdentity(ticket)
	if err != nil || rootID == "" {
		return "", fmt.Errorf("session identity unavailable for %s", ticket.Handle)
	}
	entries, err := harnessidentity.ExecList()
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		rec := entry.Record
		if rec.Me != ticket.Handle || !fsq.SamePersistedTreeIdentity(rootID, rec.RootID) {
			continue
		}
		if state, why := launch.InspectHolder(rec.Holder); state != launch.LeaseStale {
			return "", fmt.Errorf("seat process for %s is not proven exited (%s)", ticket.Handle, why)
		}
	}
	observation := inspectWakeLock(ticket.SessionRoot, ticket.Handle)
	if !observation.Exists && observation.Status == wakeLockMissing {
		return "", nil
	}
	if runtime.GOOS == "darwin" && wakeLockStaleFromProcessExamination(observation) {
		return "", nil
	}
	return "", fmt.Errorf("previous wake is %s; inspect amq wake check --me %s", observation.Status, ticket.Handle)
}

type managedExecState int

const (
	managedExecUnknown managedExecState = iota
	managedExecLive
	managedExecNotRunning
)

type managedExecObservation struct {
	state  managedExecState
	reason string
}

// inspectManagedSeatExecHolder resolves the process that execs a managed seat.
// Recovery and doorbell reporting share this lookup, but make their own
// independent decisions about wake ownership and readiness.
func inspectManagedSeatExecHolder(ticket launch.ExecutionTicket) (launch.HolderIdentity, managedExecObservation) {
	if holder := ticket.SeatExecHolder(); holder != nil {
		return *holder, inspectManagedExecHolder(*holder)
	}
	defaultTmux := ticket.Backend == launch.LauncherTMux && !ticket.RecoverExitedSeat
	if !defaultTmux {
		return launch.HolderIdentity{}, managedExecObservation{reason: "seat has no recorded exec holder"}
	}
	return defaultTmuxExecHolder(ticket)
}

func liveManagedSeatExecHolder(ticket launch.ExecutionTicket) (launch.HolderIdentity, error) {
	holder, observation := inspectManagedSeatExecHolder(ticket)
	if observation.state != managedExecLive {
		return launch.HolderIdentity{}, errors.New(observation.reason)
	}
	return holder, nil
}

func inspectManagedExecHolder(holder launch.HolderIdentity) managedExecObservation {
	state, reason := launch.InspectHolder(holder)
	switch state {
	case launch.LeaseValid:
		return managedExecObservation{state: managedExecLive}
	case launch.LeaseMissing, launch.LeaseStale:
		return managedExecObservation{state: managedExecNotRunning, reason: reason}
	default:
		return managedExecObservation{reason: reason}
	}
}

func defaultTmuxExecHolder(ticket launch.ExecutionTicket) (launch.HolderIdentity, managedExecObservation) {
	if ticket.ProviderProcess != nil {
		return *ticket.ProviderProcess, inspectManagedExecHolder(*ticket.ProviderProcess)
	}
	rootID, err := ticketRootIdentity(ticket)
	if err != nil || rootID == "" {
		return launch.HolderIdentity{}, managedExecObservation{reason: fmt.Sprintf("session identity unavailable for %s", ticket.Handle)}
	}
	entries, err := harnessidentity.ExecList()
	if err != nil {
		return launch.HolderIdentity{}, managedExecObservation{reason: err.Error()}
	}
	for _, entry := range entries {
		if !entry.Current {
			continue
		}
		rec := entry.Record
		if rec.Me != ticket.Handle || !fsq.SamePersistedTreeIdentity(rootID, rec.RootID) {
			continue
		}
		if observation := inspectManagedExecHolder(rec.Holder); observation.state == managedExecLive {
			return rec.Holder, observation
		}
	}
	return launch.HolderIdentity{}, managedExecObservation{state: managedExecNotRunning, reason: fmt.Sprintf("seat %s has no verified live exec identity", ticket.Handle)}
}
