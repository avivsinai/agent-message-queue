package launch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const executionLockSuffix = ".lock"

// ExecutionLock records the stable lock beside a seat's execution ticket. The
// open capability is process-local and is never serialized; Path is evidence
// that a new ticket's provider inherited this lock.
type ExecutionLock struct {
	Path string `json:"path"`

	sessionRoot     string
	sessionIdentity string
	handle          string
	file            *os.File
}

// AcquireExecutionLock takes the seat's lifetime lock before the final
// execution acknowledgement. PrepareExecution records it under the session
// lease and handle lock. The caller closes it only if exec does not happen.
func AcquireExecutionLock(root *fsq.DeliveryRoot, handle string) (*ExecutionLock, error) {
	if root == nil {
		return nil, fmt.Errorf("missing pinned session root")
	}
	if err := fsq.ValidateHandle(handle); err != nil {
		return nil, err
	}
	session, identity, err := canonicalDirectory(root.Base())
	if err != nil {
		return nil, fmt.Errorf("execution lock session identity: %w", err)
	}
	file, err := root.OpenLockFile(executionDirectory, handle+executionLockSuffix, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open execution lock: %w", err)
	}
	info, err := file.Stat()
	if err != nil || info.Mode().Perm() != 0o600 {
		_ = file.Close()
		if err != nil {
			return nil, fmt.Errorf("inspect execution lock: %w", err)
		}
		return nil, fmt.Errorf("execution lock permissions are %04o, want 0600", info.Mode().Perm())
	}
	held, err := tryExecutionLock(file)
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("acquire execution lock: %w", err)
	}
	if !held {
		_ = file.Close()
		return nil, fmt.Errorf("execution lock for seat %s is already held", handle)
	}
	if err := inheritExecutionLock(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("inherit execution lock: %w", err)
	}
	return &ExecutionLock{
		Path: handle + executionLockSuffix, sessionRoot: session,
		sessionIdentity: identity, handle: handle, file: file,
	}, nil
}

// Close releases a capability whose provider exec did not replace the
// process. Closing the inherited descriptor after provider exit has the same
// kernel effect. A ticket-decoded record has no capability and Close is a no-op.
func (l *ExecutionLock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	file := l.file
	l.file = nil
	return file.Close()
}

func executionLockRecord(capability *ExecutionLock) *ExecutionLock {
	if capability == nil {
		return nil
	}
	return &ExecutionLock{Path: capability.Path}
}

func bindExecutionLock(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket, capability *ExecutionLock) (ExecutionTicket, error) {
	if capability == nil {
		return ticket, nil
	}
	if capability.file == nil || capability.handle != ticket.Handle ||
		capability.sessionRoot != ticket.SessionRoot || capability.sessionIdentity != ticket.SessionIdentity ||
		capability.Path != ticket.Handle+executionLockSuffix {
		return ticket, fmt.Errorf("execution lock capability does not match the execution ticket")
	}
	if ticket.ExecutionLock != nil {
		if ticket.ExecutionLock.Path != capability.Path {
			return ticket, fmt.Errorf("execution ticket lock path changed")
		}
		return ticket, nil
	}
	ticket.ExecutionLock = executionLockRecord(capability)
	if err := WriteExecutionTicket(root, lease, ticket); err != nil {
		return ticket, err
	}
	return ticket, nil
}

// InspectSeatExecutionGone is the shared seat-liveness answer for launch
// admission. Local same-boot evidence retains the process identity checks.
// Across a PID namespace or boot boundary, only the inherited file lock can
// prove the difference between a live seat and one whose kernel holders ended.
func InspectSeatExecutionGone(root *fsq.DeliveryRoot, ticket ExecutionTicket) (LeaseState, string) {
	processes := ticket.seatProcesses()
	local := len(processes) > 0
	if local {
		current, err := currentHolder()
		if err != nil {
			local = false
		} else {
			for _, holder := range processes {
				if HolderFromOtherNamespace(holder) || CompareBootID(holder.BootID, current.BootID) == BootIDMismatch {
					local = false
					break
				}
			}
		}
	}
	if local {
		return ticket.SeatProcessState()
	}
	if ticket.ExecutionLock == nil {
		if len(processes) == 0 {
			return LeaseMissing, "the launch recorded no process or execution lock for this seat"
		}
		return LeaseUnverified, "seat process is outside the local namespace or boot and its ticket has no execution lock"
	}
	held, err := executionLockHeld(root, ticket.Handle)
	if err != nil {
		return LeaseUnverified, err.Error()
	}
	if held {
		return LeaseValid, "execution lock is held"
	}
	return LeaseStale, "execution lock is free"
}

func executionLockHeld(root *fsq.DeliveryRoot, handle string) (bool, error) {
	if root == nil {
		return false, errors.New("missing pinned session root")
	}
	if err := fsq.ValidateHandle(handle); err != nil {
		return false, err
	}
	file, info, err := root.OpenRegularNoFollow(filepath.Join(executionDirectory, handle+executionLockSuffix))
	if err != nil {
		return false, fmt.Errorf("execution lock is not readable: %w", err)
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 {
		return false, fmt.Errorf("execution lock permissions are %04o, want 0600", info.Mode().Perm())
	}
	acquired, err := tryExecutionLock(file)
	if err != nil {
		return false, fmt.Errorf("execution lock state is unverified: %w", err)
	}
	if acquired {
		return false, nil
	}
	return true, nil
}

type boundSeatsGone struct {
	required  bool
	allGone   bool
	allLocked bool
	handle    string
	reason    string
}

func inspectBoundSeatsGone(root *fsq.DeliveryRoot, binding BindingRecord) boundSeatsGone {
	result := boundSeatsGone{allGone: true, allLocked: true}
	seen := map[string]bool{}
	tickets := []ExecutionTicket{}
	current, currentErr := currentHolder()
	for _, resource := range binding.Resources.Resources {
		handle := resource.Agent
		if handle == "" || seen[handle] {
			continue
		}
		seen[handle] = true
		ticket, err := LoadExecutionTicket(root, handle)
		if errors.Is(err, os.ErrNotExist) {
			result.allLocked = false
			continue
		}
		if err != nil {
			return boundSeatsGone{required: true, handle: handle, reason: "execution ticket is unreadable: " + err.Error()}
		}
		tickets = append(tickets, ticket)
		if ticket.ExecutionLock != nil {
			result.required = true
		} else {
			result.allLocked = false
		}
		processes := ticket.seatProcesses()
		if len(processes) > 0 && currentErr != nil {
			result.required = true
		}
		for _, holder := range processes {
			if HolderFromOtherNamespace(holder) || CompareBootID(holder.BootID, current.BootID) == BootIDMismatch {
				result.required = true
			}
		}
	}
	if !result.required {
		return result
	}
	for _, ticket := range tickets {
		state, reason := InspectSeatExecutionGone(root, ticket)
		if state != LeaseStale {
			return boundSeatsGone{required: true, handle: ticket.Handle, reason: reason}
		}
	}
	result.allLocked = result.allLocked && len(tickets) > 0
	return result
}
