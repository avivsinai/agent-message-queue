package cli

import (
	"fmt"
	"runtime"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/execidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/pi"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

// checkManagedSeatRuntime joins the wake and provider's independent reports
// to the exact exec. A launch record alone describes the requested session.
func checkManagedSeatRuntime(ticket launch.ExecutionTicket, state launch.SeatRuntimeState) (string, error) {
	exited := state == launch.SeatExited || state == launch.SeatWaiting
	replacement := state == launch.SeatExited || state == launch.SeatReplacement
	if replacement && ticket.Provider != launch.PiProvider && ticket.Provider != launch.ClaudeProvider {
		return "", fmt.Errorf("runtime conversation evidence unavailable for %s", ticket.Provider)
	}
	root, handle := ticket.SessionRoot, ticket.Handle
	holder := ticket.SeatExecHolder()
	if holder == nil {
		return "", fmt.Errorf("seat has no recorded exec holder")
	}
	exec := *holder
	observation := inspectWakeLock(root, handle)
	if exited && !observation.Exists && observation.Status == wakeLockMissing {
		return "", nil
	}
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
	// A neighbor supplies its original process, record and wake. Only the
	// replaced process must establish that it resumed the requested ID.
	wake := fmt.Sprintf("%s/%d/%s", lock.Generation, lock.PID, lock.ProcessStart)
	if !replacement {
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
			id = (conversationSources{claudeDir: claudeConfigDir()}).claudeSessionID(execidentity.Record{Holder: exec, StartUnix: start})
		}
	}
	if id == "" || id != ticket.ConversationID {
		return "", fmt.Errorf("running provider has not confirmed saved conversation %s", ticket.ConversationID)
	}
	return wake, nil
}
