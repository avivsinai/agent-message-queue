package launch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const executionLockSuffix = ".lock"

// ExecutionLock is the open lifetime lock of one seat. The seat's program
// inherits it, so the kernel frees it when the last process of the seat ends,
// in whatever container or host that process ran. The execution ticket records
// the file's identity.
type ExecutionLock struct {
	identity string
	file     *os.File
}

// AcquireExecutionLock takes the lifetime lock beside the seat's execution
// ticket. The lock is shared: a child that outlives the seat's last program
// keeps the lock held but never blocks the next one. It returns nil for a
// provider that is not known to keep the file open, and on a platform without
// file locks.
func AcquireExecutionLock(root *fsq.DeliveryRoot, handle string) (*ExecutionLock, error) {
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return nil, fmt.Errorf("load execution ticket for lock: %w", err)
	}
	switch ticket.Provider {
	case ClaudeProvider, CodexProvider, PiProvider, AgyProvider:
		// These providers were measured to keep the inherited descriptor open.
	default:
		return nil, nil
	}
	file, err := openAdvisoryLock(root, filepath.Join(executionDirectory, handle+executionLockSuffix))
	if err != nil {
		return nil, fmt.Errorf("open execution lock: %w", err)
	}
	err = lock.LockShared(file)
	if errors.Is(err, lock.ErrUnsupported) {
		return nil, file.Close()
	}
	var identity string
	if err == nil {
		identity, err = openFileIdentity(file)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("acquire execution lock: %w", err), file.Close())
	}
	return &ExecutionLock{identity: identity, file: file}, nil
}

// Close releases the lock of a seat whose program did not start.
func (l *ExecutionLock) Close() error {
	if l == nil {
		return nil
	}
	return l.file.Close()
}

func openFileIdentity(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	return fsq.StableFileIdentityInfo(info)
}

// executionLockState reports whether any process still holds the lock that a
// ticket recorded. Only the recorded file, taken free, proves the seat gone.
func executionLockState(root *fsq.DeliveryRoot, handle, recorded string) (LeaseState, string) {
	name := filepath.Join(executionDirectory, handle+executionLockSuffix)
	// NFS grants an exclusive lock only on a writable descriptor. Opening for
	// write also creates, so prove first that the file exists.
	_, err := root.Lstat(name)
	var file *os.File
	if err == nil {
		file, err = openAdvisoryLock(root, name)
	}
	if err != nil {
		return LeaseUnverified, "its execution lock is not readable: " + err.Error()
	}
	defer func() { _ = file.Close() }()
	identity, err := openFileIdentity(file)
	if err != nil {
		return LeaseUnverified, "its execution lock is not readable: " + err.Error()
	}
	if !fsq.SamePersistedTreeIdentity(recorded, identity) {
		return LeaseUnverified, "its execution lock is not the file that the launch recorded"
	}
	free, err := lock.TryLock(file)
	if err != nil {
		return LeaseUnverified, "its execution lock state is unknown: " + err.Error()
	}
	if !free {
		return LeaseValid, "its execution lock is held"
	}
	return LeaseStale, "its execution lock is free"
}

// seatEnd answers whether the last run of one seat ended.
type seatEnd struct {
	handle string
	// recorded is false when the seat has no execution ticket.
	recorded bool
	// container is true when the run was recorded in another container.
	container bool
	// held is true when the seat's lifetime lock is held, which proves the run
	// live wherever it is read.
	held bool
	// starting is true when the lock is held for a pending ticket that records
	// no process, so where its wrapper runs is unknown.
	starting bool
	// state is LeaseStale only when the run is proven ended.
	state  LeaseState
	reason string
}

func (s seatEnd) sameBootRefusal() string {
	return fmt.Sprintf("Seat %s may still run on this computer: AMQ cannot prove that it ended (%s). No seats were changed. Inspect the seat and retry only after it exits.", s.handle, s.reason)
}

func (s seatEnd) refusal() string {
	if s.starting {
		return fmt.Sprintf("Seat %s is still starting here or in another container (its execution lock is held). No seats were changed. Run the same command again after that start ends.", s.handle)
	}
	if s.state == LeaseValid && !s.held {
		return fmt.Sprintf("Seat %s still runs on this computer (%s). No seats were changed. Exit it, then run the same command again.", s.handle, s.reason)
	}
	if s.state == LeaseValid {
		return fmt.Sprintf("Seat %s still runs in another container or host (%s). No seats were changed. AMQ can continue by itself after that seat ends.", s.handle, s.reason)
	}
	return fmt.Sprintf("Seat %s may still run in another container or host: AMQ cannot prove that it ended (%s). No seats were changed. Continue in the container or host that started it; if that one no longer exists, use another session name for new work.", s.handle, s.reason)
}

// inspectSeatEnd is the one answer to "is this seat gone?". For a recorded
// process of this pid namespace and boot, only the process check decides and
// the lock is not read. Elsewhere, and for a ticket that records no process,
// the lock decides. Without a lock, a seat of another pid namespace stays
// unproven, and a reboot of the machine itself keeps its process check, which
// proves every process of an earlier boot gone.
func inspectSeatEnd(root *fsq.DeliveryRoot, handle string) seatEnd {
	seat := seatEnd{handle: handle}
	ticket, err := LoadExecutionTicket(root, handle)
	if errors.Is(err, os.ErrNotExist) {
		seat.state, seat.reason = LeaseMissing, "it has no execution ticket"
		return seat
	}
	seat.recorded = true
	if err != nil {
		seat.state, seat.reason = LeaseUnverified, "its execution ticket is not readable: "+err.Error()
		return seat
	}
	processes := ticket.seatProcesses()
	foreign, rebooted := false, false
	for _, holder := range processes {
		foreign = foreign || HolderFromOtherNamespace(holder)
		rebooted = rebooted || holderFromOtherBoot(holder)
		seat.container = seat.container || foreign || holderFromEndedContainer(holder)
	}
	switch {
	case ticket.ExecutionLock != "" && (foreign || rebooted || len(processes) == 0):
		seat.state, seat.reason = executionLockState(root, handle, ticket.ExecutionLock)
		seat.held = seat.state == LeaseValid
		seat.starting = seat.held && len(processes) == 0 && ticket.State == ExecutionPending
	case foreign:
		seat.state, seat.reason = LeaseUnverified, "its launch recorded no execution lock"
	case len(processes) == 0 && (ticket.State == ExecutionPending || ticket.Reason == "spawn_failed"):
		// A program starts only after its wrapper moves the ticket out of
		// pending, and a new launch replaces the nonce that the wrapper needs.
		// A recorded spawn failure says that the program never ran.
		seat.state, seat.reason = LeaseStale, "it never started"
	default:
		seat.state, seat.reason = ticket.SeatProcessState()
	}
	return seat
}

// teamEnd is the answer for every seat of one session.
type teamEnd struct {
	// elsewhere is true when any seat was recorded in another container, the
	// caller knows the binding is foreign, or the layout preceded a reboot.
	// When false, only live changes anything: the checks of the layout decide
	// the rest.
	elsewhere bool
	// live is the first seat whose held lock proves it live, here or elsewhere.
	live *seatEnd
	// local is the first seat whose recorded process is live in this pid
	// namespace. No lock is read for it.
	local *seatEnd
	// unproven is the first seat not proven ended, for a team elsewhere.
	unproven *seatEnd
}

// inspectTeamEnd asks inspectSeatEnd for each seat of the binding, when there
// is one, and for each of handles. One bound seat without proof leaves the
// whole team unproven, also when its ticket is missing. Only a reboot of the
// machine itself, with no seat in a container, ends a bound seat that recorded
// no process. An unbound seat without a ticket never had a run.
func inspectTeamEnd(root *fsq.DeliveryRoot, binding *BindingRecord, foreign bool, handles ...string) teamEnd {
	team := teamEnd{elsewhere: foreign}
	bound := map[string]bool{}
	container := containerNamespace(pidNamespace())
	if binding != nil {
		team.elsewhere = team.elsewhere || holderFromOtherBoot(HolderIdentity{BootID: binding.BootID})
		var seats []string
		for _, resource := range binding.Resources.Resources {
			if resource.Agent != "" && !bound[resource.Agent] {
				bound[resource.Agent] = true
				seats = append(seats, resource.Agent)
			}
		}
		handles = append(seats, handles...)
	}
	var unproven, unrecorded *seatEnd
	seen := map[string]bool{}
	for _, handle := range handles {
		if seen[handle] {
			continue
		}
		seen[handle] = true
		seat := inspectSeatEnd(root, handle)
		if !seat.recorded && !bound[handle] {
			continue
		}
		container = container || seat.container
		team.elsewhere = team.elsewhere || seat.container
		if seat.held && team.live == nil {
			team.live = &seat
		}
		if seat.state == LeaseValid && !seat.held && team.local == nil {
			team.local = &seat
		}
		if seat.state == LeaseMissing && unrecorded == nil {
			unrecorded = &seat
		} else if seat.state != LeaseStale && seat.state != LeaseMissing && unproven == nil {
			unproven = &seat
		}
	}
	if unproven == nil && (foreign || container) {
		unproven = unrecorded
	}
	if team.elsewhere {
		team.unproven = unproven
	}
	return team
}

func plannedAgentHandles(planned []plannedAgent) []string {
	handles := make([]string, 0, len(planned))
	for _, agent := range planned {
		handles = append(handles, agent.plan.Handle)
	}
	return handles
}

func inspectPlannedTeam(root *fsq.DeliveryRoot, binding *BindingRecord, planned []plannedAgent, foreign bool) teamEnd {
	return inspectTeamEnd(root, binding, foreign, plannedAgentHandles(planned)...)
}

// unprovenRebindEvidence warns the owner without claiming that an unproven
// seat is live. The owner's confirmation can supply the missing fact.
func unprovenRebindEvidence(root *fsq.DeliveryRoot, binding *BindingRecord, planned []plannedAgent, foreign bool) string {
	seat := inspectPlannedTeam(root, binding, planned, foreign).unproven
	if seat == nil {
		return ""
	}
	return fmt.Sprintf("Seat %s may still run in another container or host: AMQ cannot prove that it ended (%s).", seat.handle, seat.reason)
}

func withAdditionalEvidence(existing, detail string) string {
	if detail == "" {
		return existing
	}
	if existing == "" {
		return detail
	}
	return existing + "; " + detail
}

// refuseSecondTeam refuses to start seats while an earlier run of them is not
// over. A held lock always refuses. With needProof every recorded seat of a team
// elsewhere must also be proven ended; without it a terminal rebind can ask the
// owner about the remaining uncertainty.
func refuseSecondTeam(root *fsq.DeliveryRoot, binding *BindingRecord, planned []plannedAgent, foreign, needProof bool, result *ReconcileResult) bool {
	team := inspectPlannedTeam(root, binding, planned, foreign)
	refused := team.live
	if refused == nil && needProof {
		refused = team.unproven
	}
	return refuseForSeat(refused, planned, result)
}

// refuseLeavingLiveTeam refuses a rebind that leaves the old layout while one
// of its seats runs, in this pid namespace or with a held lock.
func refuseLeavingLiveTeam(root *fsq.DeliveryRoot, binding *BindingRecord, planned []plannedAgent, result *ReconcileResult) bool {
	team := inspectPlannedTeam(root, binding, planned, false)
	live := team.live
	if live == nil {
		live = team.local
	}
	return refuseForSeat(live, planned, result)
}

// refuseForSeat writes the refusal that names seat, when there is one.
func refuseForSeat(seat *seatEnd, planned []plannedAgent, result *ReconcileResult) bool {
	if seat == nil {
		return false
	}
	result.AggregateCode, result.Outcome, result.Reason = 6, OutcomeActionRequired, "seat_live_or_unverified"
	result.Detail = seat.refusal()
	markPlannedAgents(result, planned, 6, result.Reason)
	return true
}
