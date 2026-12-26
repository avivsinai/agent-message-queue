package cli

import (
	"fmt"
	"os"
	"slices"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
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
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
	ProcessGone bool   `json:"process_gone,omitempty"`
}

func inspectManagedSeatDoorbell(root *fsq.DeliveryRoot, handle string, scan *harnessidentity.ExecCurrentScan) *managedDoorbell {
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
	result := inspectManagedTicketDoorbell(ticket, root.Base(), scan)
	if !result.ProcessGone {
		return &result
	}
	// Exit evidence counts only for this seat of the current layout on this
	// host. A ticket of a closed or another layout keeps its doorbell without it.
	binding, err := launch.LoadBinding(root)
	if err != nil && !os.IsNotExist(err) {
		return &managedDoorbell{State: doorbellUnknown, Reason: "launch binding is unreadable"}
	}
	layout, _ := ticket.SeatLayout()
	bound := slices.ContainsFunc(binding.Resources.Resources, func(resource launch.ResourceIdentity) bool {
		return resource.Agent == handle
	})
	if err != nil || layout != binding.LaunchNonce || !bound {
		result.ProcessGone = false
		return &result
	}
	hostname, err := os.Hostname()
	if err != nil || launch.CompareHostIdentity(binding.HostIdentity, hostname) != launch.HostMatch {
		return &managedDoorbell{State: doorbellUnknown, Reason: "launch binding host is not verified as this host"}
	}
	return &result
}

func inspectManagedTicketDoorbell(ticket launch.ExecutionTicket, deliveryRootBase string, scan *harnessidentity.ExecCurrentScan) managedDoorbell {
	_, observation := launch.InspectManagedSeatExecHolder(ticket, deliveryRootBase, scan)
	if observation.State == managedExecNotRunning {
		// A stale ticket holder does not prove that a hand-restarted coop seat exited.
		if _, current := launch.InspectCurrentCoopExecHolder(ticket, deliveryRootBase, scan); current.State != managedExecNotRunning {
			observation = current
		}
	} else if observation.State == managedExecUnknown && managedSpawnFailed(ticket) {
		// A failed spawn that recorded no process does not prove that no seat
		// was started by hand: the current coop-exec record decides.
		if state, _ := ticket.SeatProcessState(); state == launch.LeaseMissing {
			_, observation = launch.InspectCurrentCoopExecHolder(ticket, deliveryRootBase, scan)
		}
	}
	processGone := managedSeatProcessGone(ticket, observation)
	executed := ticket.State == launch.ExecutionAcknowledged ||
		ticket.State == launch.ExecutionSpawnAttempted && ticket.Mode == launch.AdapterModeCapture && !ticket.PreSpawnAcquire
	if !executed {
		return managedDoorbell{State: doorbellNotRunning, Reason: "the harness has not started", ProcessGone: processGone}
	}
	switch observation.State {
	case managedExecLive:
	case managedExecNotRunning:
		return managedDoorbell{State: doorbellNotRunning, Reason: observation.Reason, ProcessGone: processGone}
	default:
		return managedDoorbell{State: doorbellUnknown, Reason: observation.Reason, ProcessGone: processGone}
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
	// The status alone names the problem: the read detail of an unreadable
	// lock holds its local path.
	return managedDoorbell{State: doorbellUnknown, Reason: fmt.Sprintf("wake lock is %s", wakeObservation.Status)}
}

// managedSeatProcessGone requires positive exit evidence. A live or
// unverified process, including a current coop-exec fallback, fails closed.
func managedSeatProcessGone(ticket launch.ExecutionTicket, observation managedExecObservation) bool {
	state, _ := ticket.SeatProcessState()
	if observation.State == managedExecLive || state == launch.LeaseValid || state == launch.LeaseUnverified {
		return false
	}
	if state == launch.LeaseStale {
		return observation.State == managedExecNotRunning
	}
	// With no recorded process, a terminal spawn failure proves gone only
	// when the current coop-exec lookup finds no running process.
	return managedSpawnFailed(ticket) && observation.State == managedExecNotRunning
}

// managedSpawnFailed reports a launch that ended in a terminal spawn failure.
// FailedSeatTicketAbandonable also requires a replacement nonce, which a
// doorbell does not have; this is its Pending-or-SpawnAttempted failure rule.
func managedSpawnFailed(ticket launch.ExecutionTicket) bool {
	return (ticket.State == launch.ExecutionPending || ticket.State == launch.ExecutionSpawnAttempted) && ticket.Reason == "spawn_failed"
}
