package launch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// PiAlias uses the lexical provider executable in the authorized argv. A
// symlink may resolve to stock pi; its declared name still selects this contract.
func (t ExecutionTicket) PiAlias() string {
	if t.Provider != PiProvider || t.Mode != AdapterModeMint {
		return ""
	}
	exe, err := providerExecutable(AgentPlan{Argv: t.TargetArgv, Wrapper: t.Wrapper})
	if err != nil || ProviderForExecutable(exe) == PiProvider {
		return ""
	}
	return filepath.Base(exe)
}

func (r ConversationRecord) piSessionRemedy() string {
	if r.PiSession == nil {
		return ""
	}
	reported := "none reported"
	if r.PiSession.Reported != "" {
		reported = "reported " + r.PiSession.Reported
	}
	return fmt.Sprintf("%s requested Pi session %s (%s); enable the Pi bridge and wake, or explicitly start fresh with --fresh", r.Handle, r.PiSession.Requested, reported)
}

func dispatchPiAlias(root *fsq.DeliveryRoot, lease *Lease, t ExecutionTicket) (ExecutionTicket, error) {
	r, err := LoadConversation(root, t.Handle)
	if err != nil {
		return t, err
	}
	pending := r.State == CapturePending && r.LaunchNonce == t.LaunchNonce && r.PiSession == nil
	resume := r.State == CaptureReady && r.Identity == (ConversationIdentity{Provider: PiProvider, ID: t.ConversationID})
	if !pending && !resume {
		return t, fmt.Errorf("saved Pi conversation does not match execution target")
	}
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		return t, err
	}
	if holder.BootID == "" {
		return t, fmt.Errorf("managed Pi provider boot identity unavailable")
	}
	t, err = compareAndSwapExecutionTicket(root, lease, t.Handle, ExecutionPending, ExecutionSpawnAttempted, "spawn_attempted", func(ticket *ExecutionTicket) { ticket.ProviderProcess = &holder })
	if err != nil {
		return t, err
	}
	// No exec occurs until both writes succeed. From this write onward the
	// requested ID cannot be resumed until the matching heartbeat is observed.
	r = ConversationRecord{Version: ConversationVersion, Handle: t.Handle, LaunchNonce: t.LaunchNonce, State: CapturePending,
		PiSession: &PiSessionConfirmation{Requested: t.ConversationID, DispatchedAt: time.Now().UTC()}}
	if err := WriteConversation(root, lease, r); err != nil {
		return t, err
	}
	return CompareAndSwapExecutionTicket(root, lease, t.Handle, ExecutionSpawnAttempted, ExecutionAcknowledged, "child_spawn_acknowledged")
}

const PiConfirmationWindow = 30 * time.Second

// ConfirmPiSession takes one observation. The wake samples without the lease.
// When a sample can settle the record, it rechecks the ticket and conversation
// under the exact handle lock. A changed generation ends the observation.
func ConfirmPiSession(root *fsq.DeliveryRoot, handle, nonce string, owner HolderIdentity, report harness.PiSessionReport, now time.Time) (done bool, err error) {
	t, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return true, err
	}
	if t.LaunchNonce != nonce || t.PiAlias() == "" {
		return true, nil
	}
	if t.State == ExecutionPending || t.State == ExecutionSpawnAttempted {
		return false, nil
	}
	if t.State != ExecutionAcknowledged || t.ProviderProcess == nil || !samePiProcess(owner, *t.ProviderProcess) {
		return true, nil
	}
	r, err := LoadConversation(root, handle)
	if err != nil {
		return true, err
	}
	if r.LaunchNonce != nonce || r.State != CapturePending || r.PiSession == nil {
		return true, nil
	}
	dispatchedAt := r.PiSession.DispatchedAt
	deadline := dispatchedAt.Add(PiConfirmationWindow)
	id, pid, reportedAt := report.SessionID, report.PID, report.At
	valid := harness.ValidPiSessionID(id) && !reportedAt.Before(dispatchedAt) && !reportedAt.After(now) && !reportedAt.After(deadline)
	var reporter HolderIdentity
	if valid {
		reporter, err = HolderOf(pid)
		start, startErr := ProcessStartTime(reporter)
		valid = err == nil && reporter.BootID != "" && startErr == nil && !reportedAt.Before(start) && ProcessRunsUnder(pid, *t.ProviderProcess)
	}
	if !valid && now.Before(deadline) {
		return false, nil
	}
	lease, err := AcquireLease(root, nonce)
	if err != nil {
		var held *LeaseHeldError
		if errors.As(err, &held) {
			return false, nil
		}
		return true, err
	}
	defer func() { err = errors.Join(err, lease.Release()) }()
	if err := lease.LockHandles(handle); err != nil {
		return true, err
	}
	current, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return true, err
	}
	if current.LaunchNonce != nonce || current.State != ExecutionAcknowledged || current.ProviderProcess == nil || *current.ProviderProcess != *t.ProviderProcess || current.ConversationID != t.ConversationID {
		return true, nil
	}
	r, err = LoadConversation(root, handle)
	if err != nil {
		return true, err
	}
	if r.State != CapturePending || r.LaunchNonce != nonce || r.PiSession == nil || r.PiSession.Requested != current.ConversationID || !r.PiSession.DispatchedAt.Equal(dispatchedAt) {
		return true, nil
	}
	if valid {
		state, _ := InspectHolder(reporter)
		valid = state == LeaseValid && ProcessRunsUnder(pid, *current.ProviderProcess)
	}
	if valid && id == current.ConversationID {
		markMintReady(&r, current)
	} else {
		if !valid && now.Before(deadline) {
			return false, nil
		}
		r.State = CaptureStale
		r.Reason = "pi_session_not_reported"
		if valid {
			r.PiSession.Reported = id
			r.Reason = "pi_session_mismatch"
		}
	}
	return true, WriteConversation(root, lease, r)
}

func samePiProcess(a, b HolderIdentity) bool {
	return a.PID == b.PID && a.PIDNamespace == b.PIDNamespace && a.ProcessStart != "" && a.ProcessStart == b.ProcessStart && CompareBootID(a.BootID, b.BootID) == BootIDMatch
}
