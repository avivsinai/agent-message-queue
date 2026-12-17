package cli

import (
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const (
	doorbellOK            = "ok"
	doorbellNoWake        = "no_wake"
	doorbellNotRunning    = "not_running"
	doorbellNotApplicable = "not_applicable"
	doorbellUnknown       = "unknown"
)

func managedDoorbellRemedyFor(handle string) string {
	return "remedy: " + newWakeRemedy("amq", "wake", "check", "--me", handle).String()
}

// managedDoorbell reports only whether a running managed seat has a doorbell.
// It is deliberately separate from recovery's exact wake-owner validation.
type managedDoorbell struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

func inspectManagedSeatDoorbell(root *fsq.DeliveryRoot, handle string) *managedDoorbell {
	if root == nil {
		return nil
	}
	ticket, err := launch.LoadExecutionTicket(root, handle)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return &managedDoorbell{State: doorbellUnknown, Reason: "execution ticket is unreadable"}
	}
	result := inspectManagedTicketDoorbell(ticket)
	return &result
}

func inspectManagedTicketDoorbell(ticket launch.ExecutionTicket) managedDoorbell {
	executed := ticket.State == launch.ExecutionAcknowledged ||
		ticket.State == launch.ExecutionSpawnAttempted && ticket.Mode == launch.AdapterModeCapture && !ticket.PreSpawnAcquire
	if !executed {
		return managedDoorbell{State: doorbellNotRunning, Reason: "the harness has not started"}
	}
	_, observation := inspectManagedSeatExecHolder(ticket)
	switch observation.state {
	case managedExecLive:
	case managedExecNotRunning:
		return managedDoorbell{State: doorbellNotRunning, Reason: observation.reason}
	default:
		return managedDoorbell{State: doorbellUnknown, Reason: observation.reason}
	}
	if launch.CanonicalExecutionOptions(ticket.Execution).WakeMode != "enabled" {
		return managedDoorbell{State: doorbellNotApplicable, Reason: "wake is disabled"}
	}
	wakeObservation := inspectWakeLock(ticket.SessionRoot, ticket.Handle)
	if wakeObservation.Status == wakeLockValid && wakeObservation.IdentityConfirmed && wakeObservation.Process.Running {
		return managedDoorbell{State: doorbellOK}
	}
	if !wakeObservation.Exists && wakeObservation.Status == wakeLockMissing {
		return managedDoorbell{State: doorbellNoWake, Reason: "no wake lock"}
	}
	if wakeLockStaleFromProcessExamination(wakeObservation) {
		return managedDoorbell{State: doorbellNoWake, Reason: wakeObservation.Reason}
	}
	if wakeObservation.Reason == "" {
		wakeObservation.Reason = fmt.Sprintf("wake lock is %s", wakeObservation.Status)
	}
	return managedDoorbell{State: doorbellUnknown, Reason: wakeObservation.Reason}
}
