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
func checkManagedSeatRuntime(ticket launch.ExecutionTicket, state launch.SeatRuntimeState, deliveryRootBase string) (string, error) {
	if state == launch.SeatExited && ticket.Provider == launch.CodexProvider && launch.ResumeProofSupported(ticket) {
		if err := proveCodexExited(ticket); err != nil {
			return "", fmt.Errorf("%w for codex: %w", launch.ErrResumeProofUnavailable, err)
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
	return checkSeatRuntime(ticket, state, true, deliveryRootBase)
}

// checkFreshSeatRuntime verifies holder and wake evidence for fresh seat
// operations (amq launch seat replace/remove) without requiring saved-
// conversation resume proof.
func checkFreshSeatRuntime(ticket launch.ExecutionTicket, state launch.SeatRuntimeState, deliveryRootBase string) (string, error) {
	return checkSeatRuntime(ticket, state, false, deliveryRootBase)
}

func checkSeatRuntime(ticket launch.ExecutionTicket, state launch.SeatRuntimeState, verifyResumedConversation bool, deliveryRootBase string) (string, error) {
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
		resolved, err := liveManagedSeatExecHolder(ticket, deliveryRootBase)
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
	wakeDisabled := !exited && ticket.Execution != nil && ticket.Execution.WakeMode == "disabled"
	if wakeDisabled {
		if observation.Exists || observation.Status != wakeLockMissing {
			return "", fmt.Errorf("unexpected wake lock while wake is disabled; inspect %s", seatWakeLockRemedy(root, handle))
		}
		wake = "disabled"
	} else {
		lock := observation.Lock
		owner := lock.Owner
		if owner == nil && lock.ResumeSchema == wakelock.ResumeSchemaV2 {
			owner = lock.ResumeOwner
		}
		if owner == nil || wakelock.ValidateAuthoritativeOwner(*owner) != nil || owner.PID != exec.PID || owner.ProcessStart != exec.ProcessStart || launch.CompareBootID(owner.BootID, exec.BootID) != launch.BootIDMatch || lock.Agent != handle || lock.Generation == "" {
			inspect := seatWakeLockRemedy(root, handle)
			if !exited {
				// A running agent needs a wake of its own, so the check decides.
				inspect = wakeInspectRemedy(root, handle).String()
			}
			return "", fmt.Errorf("wake owner does not match the recorded exec; inspect %s", inspect)
		}
		// Linux wake locks lack a PID namespace. A live process tree can prove
		// ownership there, but that evidence disappears when the exec exits.
		// Darwin has one PID space, so a positively stale matching lock suffices.
		if exited {
			if runtime.GOOS == "darwin" && wakeLockStaleFromProcessExamination(observation) {
				return "", nil
			}
			return "", fmt.Errorf("previous wake is %s; inspect %s", observation.Status, seatWakeLockRemedy(root, handle))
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
	var proofErr error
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
		} else {
			proofErr = err
		}
	}
	if id == "" || id != ticket.ConversationID {
		if proofErr != nil {
			return "", fmt.Errorf("running provider has not confirmed saved conversation %s: %w", ticket.ConversationID, proofErr)
		}
		return "", fmt.Errorf("running provider has not confirmed saved conversation %s", ticket.ConversationID)
	}
	return wake, nil
}

// seatWakeLockRemedy is the wake check for a lock that must go before a seat
// action can run. The check of a stale lock also names a new wake; with a live
// wake the action refuses again.
func seatWakeLockRemedy(root, handle string) string {
	return wakeInspectRemedy(root, handle).String() + " (when it names a stale lock, do only its step that removes the lock, start no wake, then run the refused command again)"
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
	return "", fmt.Errorf("previous wake is %s; inspect %s", observation.Status, seatWakeLockRemedy(ticket.SessionRoot, ticket.Handle))
}

const (
	managedExecUnknown    = launch.ManagedExecUnknown
	managedExecLive       = launch.ManagedExecLive
	managedExecNotRunning = launch.ManagedExecNotRunning
)

type managedExecObservation = launch.ManagedExecObservation

func liveManagedSeatExecHolder(ticket launch.ExecutionTicket, deliveryRootBase string) (launch.HolderIdentity, error) {
	return launch.LiveManagedSeatExecHolder(ticket, deliveryRootBase)
}
