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

// ExecutionLock records the stable lock beside a seat's execution ticket. The
// open capability is process-local and is never serialized; the path and file
// identity are evidence that a new ticket's provider inherited this lock.
type ExecutionLock struct {
	Path   string `json:"path"`
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`

	sessionRoot     string
	sessionIdentity string
	handle          string
	file            *os.File
}

// AcquireExecutionLock takes the seat's lifetime lock before provider setup.
// The descriptor remains close-on-exec until AllowExec at the final provider
// exec, so wakes and other setup helpers cannot inherit it. PrepareExecution
// records it under the session lease and handle lock. An unmeasured provider or
// a platform without flock returns no capability and retains unlocked exec.
func AcquireExecutionLock(root *fsq.DeliveryRoot, handle string) (*ExecutionLock, error) {
	if root == nil {
		return nil, fmt.Errorf("missing pinned session root")
	}
	if err := fsq.ValidateHandle(handle); err != nil {
		return nil, err
	}
	ticket, err := LoadExecutionTicket(root, handle)
	if err != nil {
		return nil, fmt.Errorf("load execution ticket for lock: %w", err)
	}
	if ticket.Provider == GrokProvider {
		return nil, nil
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
		if errors.Is(err, lock.ErrUnsupported) {
			return nil, nil
		}
		return nil, fmt.Errorf("acquire execution lock: %w", err)
	}
	if !held {
		_ = file.Close()
		return nil, fmt.Errorf("execution lock for seat %s is already held", handle)
	}
	device, inode, err := executionLockFileIdentity(info)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return &ExecutionLock{
		Path: handle + executionLockSuffix, Device: device, Inode: inode,
		sessionRoot: session, sessionIdentity: identity, handle: handle, file: file,
	}, nil
}

// AllowExec makes only the final provider image inherit the lock. No helper
// may be started after this call and before the provider exec.
func (l *ExecutionLock) AllowExec() error {
	if l == nil || l.file == nil {
		return nil
	}
	if err := inheritExecutionLock(l.file); err != nil {
		return fmt.Errorf("inherit execution lock: %w", err)
	}
	return nil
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
	return &ExecutionLock{Path: capability.Path, Device: capability.Device, Inode: capability.Inode}
}

func bindExecutionLock(root *fsq.DeliveryRoot, lease *Lease, ticket ExecutionTicket, capability *ExecutionLock) (ExecutionTicket, error) {
	if capability == nil {
		return ticket, nil
	}
	if ticket.Provider == GrokProvider {
		return ticket, fmt.Errorf("unmeasured Grok execution cannot record an execution lock")
	}
	if capability.file == nil || capability.handle != ticket.Handle ||
		capability.sessionRoot != ticket.SessionRoot || capability.sessionIdentity != ticket.SessionIdentity ||
		capability.Path != ticket.Handle+executionLockSuffix || capability.Device == 0 || capability.Inode == 0 {
		return ticket, fmt.Errorf("execution lock capability does not match the execution ticket")
	}
	if ticket.ExecutionLock != nil {
		if *ticket.ExecutionLock != *executionLockRecord(capability) {
			return ticket, fmt.Errorf("execution ticket lock identity changed")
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
// admission. Local same-boot evidence retains only the process identity checks.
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
	held, err := executionLockHeld(root, ticket.Handle, ticket.ExecutionLock)
	if err != nil {
		return LeaseUnverified, err.Error()
	}
	if held {
		return LeaseValid, "execution lock is held"
	}
	return LeaseStale, "execution lock is free"
}

func executionLockHeld(root *fsq.DeliveryRoot, handle string, evidence *ExecutionLock) (bool, error) {
	if root == nil {
		return false, errors.New("missing pinned session root")
	}
	if err := fsq.ValidateHandle(handle); err != nil {
		return false, err
	}
	if evidence == nil || evidence.Path != handle+executionLockSuffix || evidence.Device == 0 || evidence.Inode == 0 {
		return false, errors.New("execution lock evidence is incomplete")
	}
	path := filepath.Join(executionDirectory, evidence.Path)
	file, info, err := root.OpenRegularNoFollow(path)
	if err != nil {
		return false, fmt.Errorf("execution lock is not readable: %w", err)
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 {
		return false, fmt.Errorf("execution lock permissions are %04o, want 0600", info.Mode().Perm())
	}
	if !executionLockIdentityMatches(info, evidence) {
		return false, errors.New("execution lock file identity differs from the ticket")
	}
	acquired, err := tryExecutionLock(file)
	if err != nil {
		return false, fmt.Errorf("execution lock state is unverified: %w", err)
	}
	if !acquired {
		return true, nil
	}
	// A free descriptor proves gone only while the directory entry still names
	// the ticket's inode. Recheck after locking to catch a replaced path.
	info, err = os.Lstat(filepath.Join(root.Base(), path))
	if err != nil {
		return false, fmt.Errorf("execution lock path is unverified: %w", err)
	}
	if !info.Mode().IsRegular() || !executionLockIdentityMatches(info, evidence) {
		return false, errors.New("execution lock path no longer names the ticket's file")
	}
	return false, nil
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
