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
		ticket.State == launch.ExecutionSpawnAttempted && !ticket.PreSpawnAcquire
	if !executed {
		return managedDoorbell{State: doorbellNotRunning, Reason: "the harness has not started"}
	}
	exec, err := liveManagedSeatExecHolder(ticket)
	if err != nil {
		return managedDoorbell{State: doorbellUnknown, Reason: err.Error()}
	}
	switch state, reason := launch.InspectHolder(exec); state {
	case launch.LeaseValid:
	case launch.LeaseMissing, launch.LeaseStale:
		return managedDoorbell{State: doorbellNotRunning, Reason: reason}
	default:
		return managedDoorbell{State: doorbellUnknown, Reason: reason}
	}
	if launch.CanonicalExecutionOptions(ticket.Execution).WakeMode != "enabled" {
		return managedDoorbell{State: doorbellNotApplicable, Reason: "wake is disabled"}
	}
	observation := inspectWakeLock(ticket.SessionRoot, ticket.Handle)
	if observation.Status == wakeLockValid && observation.IdentityConfirmed && observation.Process.Running {
		return managedDoorbell{State: doorbellOK}
	}
	if !observation.Exists && observation.Status == wakeLockMissing {
		return managedDoorbell{State: doorbellNoWake, Reason: "no wake lock"}
	}
	if wakeLockStaleFromProcessExamination(observation) {
		return managedDoorbell{State: doorbellNoWake, Reason: observation.Reason}
	}
	if observation.Reason == "" {
		observation.Reason = fmt.Sprintf("wake lock is %s", observation.Status)
	}
	return managedDoorbell{State: doorbellUnknown, Reason: observation.Reason}
}
