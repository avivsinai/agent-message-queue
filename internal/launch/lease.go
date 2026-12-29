package launch

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

const (
	LeaseVersion      = 1
	leaseFilename     = "lease.json"
	leaseLockFilename = "lease.lock"
	handleLockDir     = "handles"
)

type LeaseState string

const (
	LeaseMissing    LeaseState = "missing"
	LeaseValid      LeaseState = "valid"
	LeaseStale      LeaseState = "stale"
	LeaseUnverified LeaseState = "unverified"
)

// HolderIdentity is the wake-lock idiom: pid plus kernel start token and boot
// id. A lease is stale only when that holder is proven dead; unverified fails closed.
type HolderIdentity = harnessidentity.HolderIdentity

type leaseRecord struct {
	Version     int            `json:"version"`
	Holder      HolderIdentity `json:"holder"`
	LaunchNonce string         `json:"launch_nonce"`
}

// Lease is a live, process-local capability. Unexported fields keep a forged
// value from authorizing WriteBinding.
type Lease struct {
	root      *fsq.DeliveryRoot
	nonce     string
	holder    HolderIdentity
	secret    uint64
	handleIDs []string
	handles   []*os.File
	released  bool
	// admission is held for the whole lease: a transfer cannot pause the
	// queue family while a launch writes its state. A borrowed handle remains
	// owned and released by the caller.
	admission     *zapgate.Handle
	ownsAdmission bool
}

func (l *Lease) LaunchNonce() string {
	if l == nil {
		return ""
	}
	return l.nonce
}

func (l *Lease) LockedHandles() []string {
	if l == nil {
		return nil
	}
	return slices.Clone(l.handleIDs)
}

func (l *Lease) holdsHandle(handle string) bool {
	return l != nil && slices.Contains(l.handleIDs, handle)
}

type LeaseHeldError struct {
	Nonce    string
	Evidence string
	Holder   HolderIdentity
}

func (e *LeaseHeldError) Error() string {
	return fmt.Sprintf("launch lease already held (nonce %s)", e.Nonce)
}

type LeaseUnverifiedError struct {
	Evidence string
}

func (e *LeaseUnverifiedError) Error() string {
	return fmt.Sprintf("launch lease holder is unverified: %s", e.Evidence)
}

type processInfo struct {
	PID          int
	Running      bool
	StartToken   string
	BootID       string
	InspectError error
}

var inspectProcess = inspectProcessPlatform

var parentProcessID = parentProcessIDPlatform

var liveLeaseSecrets sync.Map

// These seams keep failure handling testable without changing the filesystem
// capability contract. Production calls use the standard implementations.
var leaseRandomRead = rand.Read
var removeLeaseRecord = func(root *fsq.DeliveryRoot) error {
	return root.Remove(filepath.Join(bindingDirectory, leaseFilename))
}

type LeaseInspection struct {
	State    LeaseState
	Evidence string
	Holder   HolderIdentity
	Nonce    string
}

// AcquireLease borrows an optional outer admission. Without one it owns
// admission for the lease lifetime. At most one outer handle is accepted.
func AcquireLease(root *fsq.DeliveryRoot, nonce string, outer ...*zapgate.Handle) (*Lease, error) {
	return acquireSessionLease(root, nonce, true, outer...)
}

// AcquireDeclarationLease serializes declaration with launch writers. It does
// not enforce the declaration fact because declaration owns that fact's write.
func AcquireDeclarationLease(root *fsq.DeliveryRoot, nonce string, outer ...*zapgate.Handle) (*Lease, error) {
	return acquireSessionLease(root, nonce, false, outer...)
}

func acquireSessionLease(root *fsq.DeliveryRoot, nonce string, enforceDeclaredFact bool, outer ...*zapgate.Handle) (*Lease, error) {
	if root == nil {
		return nil, fmt.Errorf("missing pinned session root")
	}
	if len(outer) > 1 {
		return nil, fmt.Errorf("launch lease accepts at most one outer admission")
	}
	var admission *zapgate.Handle
	ownsAdmission := len(outer) == 0 || outer[0] == nil
	if ownsAdmission {
		var err error
		admission, err = zapgate.Admit(root.Base())
		if err != nil {
			return nil, err
		}
	} else {
		admission = outer[0]
		if admission.Released() {
			return nil, fmt.Errorf("outer admission is released")
		}
		leaseFamily, err := zapgate.FamilyBase(root.Base())
		if err != nil {
			return nil, err
		}
		outerFamily, err := zapgate.FamilyBase(admission.Root())
		if err != nil {
			return nil, err
		}
		if leaseFamily != outerFamily {
			return nil, fmt.Errorf("outer admission does not match the launch queue family")
		}
	}
	acquired := false
	defer func() {
		if ownsAdmission && !acquired {
			admission.Release()
		}
	}()
	holder, err := currentHolder()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(nonce) == "" {
		nonce, err = generateNonce()
		if err != nil {
			return nil, err
		}
	}
	var secret uint64
	if err := withLeaseInterlock(root, func() error {
		inspection, inspectErr := inspectLeaseLocked(root)
		if inspectErr != nil {
			return inspectErr
		}
		switch inspection.State {
		case LeaseValid:
			return &LeaseHeldError{Nonce: inspection.Nonce, Evidence: inspection.Evidence, Holder: inspection.Holder}
		case LeaseUnverified:
			return &LeaseUnverifiedError{Evidence: inspection.Evidence}
		case LeaseStale, LeaseMissing:
			if enforceDeclaredFact {
				if err := checkDeclaredReservationForSession(root); err != nil {
					return err
				}
				if err := checkDeclaredFact(root); err != nil {
					return err
				}
			}
			secret, err = newSecret()
			if err != nil {
				return err
			}
			if _, loaded := liveLeaseSecrets.LoadOrStore(secret, struct{}{}); loaded {
				return fmt.Errorf("lease secret collision")
			}
			if err := writeLeaseRecord(root, leaseRecord{Version: LeaseVersion, Holder: holder, LaunchNonce: nonce}); err != nil {
				liveLeaseSecrets.Delete(secret)
				return err
			}
			return nil
		default:
			return fmt.Errorf("unknown lease state %q", inspection.State)
		}
	}); err != nil {
		return nil, err
	}
	acquired = true
	lease := &Lease{root: root, nonce: nonce, holder: holder, secret: secret, admission: admission, ownsAdmission: ownsAdmission}
	return lease, nil
}

type leasePreflightError struct{ err error }

func (e *leasePreflightError) Error() string { return e.err.Error() }
func (e *leasePreflightError) Unwrap() error { return e.err }

// acquireLeaseWithPreflight runs caller validation while the session lease is
// held. A refused preflight releases the lease before returning.
func acquireLeaseWithPreflight(root *fsq.DeliveryRoot, nonce string, preflight func() error, outer ...*zapgate.Handle) (*Lease, error) {
	lease, err := AcquireLease(root, nonce, outer...)
	if err != nil {
		return nil, err
	}
	if preflight != nil {
		if err := preflight(); err != nil {
			return nil, &leasePreflightError{err: errors.Join(err, lease.Release())}
		}
	}
	return lease, nil
}

func (l *Lease) LockHandles(handles ...string) error {
	return l.lockHandles(lockExclusive, handles...)
}

func (l *Lease) lockHandles(acquire func(*os.File) error, handles ...string) error {
	if err := l.authorizeLive(); err != nil {
		return err
	}
	if len(l.handles) != 0 {
		return fmt.Errorf("handle locks already held")
	}
	sorted := slices.Clone(handles)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	for _, handle := range sorted {
		if err := fsq.ValidateHandle(handle); err != nil {
			l.unlockHandles()
			return err
		}
		file, err := openAdvisoryLock(l.root, filepath.Join(bindingDirectory, handleLockDir, handle+".lock"))
		if err != nil {
			l.unlockHandles()
			return err
		}
		if err := acquire(file); err != nil {
			_ = file.Close()
			l.unlockHandles()
			return err
		}
		l.handles = append(l.handles, file)
		l.handleIDs = append(l.handleIDs, handle)
	}
	return nil
}

func (l *Lease) Release() error {
	if l == nil {
		return fmt.Errorf("launch lease is not held")
	}
	l.unlockHandles()
	if l.released {
		return nil
	}
	err := withLeaseInterlock(l.root, func() error {
		inspection, inspectErr := inspectLeaseLocked(l.root)
		if inspectErr != nil {
			return inspectErr
		}
		if inspection.State != LeaseValid || inspection.Nonce != l.nonce {
			return fmt.Errorf("launch lease is no longer held by this process")
		}
		return removeLeaseRecord(l.root)
	})
	// A failed durable release cannot retain either the process-local write
	// capability or an owned shared gate lock. The durable record remains for
	// ordinary stale-lease recovery.
	l.released = true
	liveLeaseSecrets.Delete(l.secret)
	l.secret = 0
	l.dropOwnedAdmission()
	return err
}

// abandonCapability drops only the process-local capability when its pinned
// root is no longer reachable through the authorized namespace. The caller
// owns any remaining filesystem diagnosis or cleanup.
func (l *Lease) abandonCapability() {
	if l == nil || l.released {
		return
	}
	l.unlockHandles()
	l.released = true
	liveLeaseSecrets.Delete(l.secret)
	l.secret = 0
	l.dropOwnedAdmission()
}

func (l *Lease) dropOwnedAdmission() {
	if l.ownsAdmission {
		l.admission.Release()
	}
	l.admission = nil
	l.ownsAdmission = false
}

func (l *Lease) authorizeWrite(root *fsq.DeliveryRoot) error {
	if err := l.authorizeLive(); err != nil {
		return err
	}
	if l.root != root {
		return fmt.Errorf("launch lease does not match the session root")
	}
	return withLeaseInterlock(root, func() error {
		inspection, err := inspectLeaseLocked(root)
		if err != nil {
			return err
		}
		if inspection.State != LeaseValid || inspection.Nonce != l.nonce {
			return fmt.Errorf("launch lease is not live")
		}
		return nil
	})
}

func (l *Lease) authorizeLive() error {
	if l == nil || l.released || l.secret == 0 || l.root == nil {
		return fmt.Errorf("launch lease is not held")
	}
	if _, ok := liveLeaseSecrets.Load(l.secret); !ok {
		return fmt.Errorf("launch lease is not held")
	}
	holder, err := currentHolder()
	if err != nil {
		return err
	}
	if holder.PID != l.holder.PID || holder.ProcessStart != l.holder.ProcessStart {
		return fmt.Errorf("launch lease holder identity no longer matches this process")
	}
	return nil
}

func (l *Lease) unlockHandles() {
	for i := len(l.handles) - 1; i >= 0; i-- {
		_ = lock.Unlock(l.handles[i])
		_ = l.handles[i].Close()
	}
	l.handles = nil
	l.handleIDs = nil
}

func inspectLeaseLocked(root *fsq.DeliveryRoot) (LeaseInspection, error) {
	file, info, err := root.OpenRegularNoFollow(filepath.Join(bindingDirectory, leaseFilename))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return LeaseInspection{State: LeaseMissing}, nil
		}
		return LeaseInspection{}, err
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 {
		return LeaseInspection{}, fmt.Errorf("lease permissions are %04o, want 0600", info.Mode().Perm())
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return LeaseInspection{}, err
	}
	var record leaseRecord
	if err := decodeStrict(data, &record); err != nil {
		return LeaseInspection{State: LeaseUnverified, Evidence: "lease file is unreadable"}, nil
	}
	if record.Version != LeaseVersion || strings.TrimSpace(record.LaunchNonce) == "" || record.Holder.PID <= 0 {
		return LeaseInspection{State: LeaseUnverified, Evidence: "lease record is incomplete"}, nil
	}
	state, evidence := classifyHolder(record.Holder, inspectProcess(record.Holder.PID))
	return LeaseInspection{State: state, Evidence: evidence, Holder: record.Holder, Nonce: record.LaunchNonce}, nil
}

func classifyHolder(recorded HolderIdentity, live processInfo) (LeaseState, string) {
	if !live.Running {
		return LeaseStale, "holder pid is not running"
	}
	if recorded.ProcessStart != "" {
		if live.StartToken == "" {
			return LeaseUnverified, evidenceOr("process start time unavailable", live.InspectError)
		}
		unknownBoot := false
		if recorded.BootID != "" && live.BootID != "" {
			switch CompareBootID(recorded.BootID, live.BootID) {
			case BootIDMismatch:
				return LeaseStale, "boot id mismatch"
			case BootIDUnknown:
				unknownBoot = true
			}
		}
		if recorded.BootID != "" && live.BootID == "" {
			return LeaseUnverified, evidenceOr("boot id unavailable", live.InspectError)
		}
		if unknownBoot {
			// Boot ids in two representations prove nothing either way.
			// Only a mixed pair from darwin reaches here, whose start
			// token is an absolute time: a different start still proves
			// the pid belongs to another process.
			if recorded.ProcessStart != live.StartToken {
				return LeaseStale, "process start time mismatch"
			}
			return LeaseUnverified, "boot ids use different representations"
		}
		if recorded.ProcessStart != live.StartToken {
			if recorded.BootID == "" {
				return LeaseUnverified, "process start time mismatch"
			}
			return LeaseStale, "process start time mismatch"
		}
		return LeaseValid, "holder identity confirmed"
	}
	return LeaseUnverified, "lease lacks process start metadata"
}

// currentHolder is this process as a lease holder. A lease record carries no
// pid namespace: an older amq reads lease records strictly, so a new field
// would make it refuse the lease.
func currentHolder() (HolderIdentity, error) {
	proc := inspectProcess(os.Getpid())
	if !proc.Running {
		return HolderIdentity{}, fmt.Errorf("current process is not running")
	}
	if proc.StartToken == "" {
		return HolderIdentity{}, fmt.Errorf("process start time unavailable")
	}
	return HolderIdentity{PID: proc.PID, ProcessStart: proc.StartToken, BootID: proc.BootID}, nil
}

var executionProcessHolder = HolderOf

// HolderOf is the identity of the running process pid, with the pid
// namespace it was read in, for a caller that records another process (a
// harness session) as a holder and checks it with InspectHolder.
func HolderOf(pid int) (HolderIdentity, error) {
	proc := inspectProcess(pid)
	if !proc.Running {
		return HolderIdentity{}, fmt.Errorf("process %d is not running", pid)
	}
	if proc.StartToken == "" {
		return HolderIdentity{}, fmt.Errorf("process start time unavailable")
	}
	return HolderIdentity{PID: proc.PID, ProcessStart: proc.StartToken, BootID: proc.BootID, PIDNamespace: pidNamespace()}, nil
}

func sameProcessHolder(a, b HolderIdentity) bool {
	return a.PID == b.PID && a.PIDNamespace == b.PIDNamespace && a.ProcessStart != "" && a.ProcessStart == b.ProcessStart && CompareBootID(a.BootID, b.BootID) == BootIDMatch
}

// BootIDComparison is the outcome of comparing a recorded boot id with one
// read now.
type BootIDComparison int

const (
	BootIDMatch BootIDComparison = iota
	BootIDMismatch
	BootIDUnknown
)

// CompareBootID compares a recorded boot id with one read now. Ids equal but
// for case match, as do two kern.boottime ("sec.nsec") forms within one
// second, since macOS moves boottime while it corrects wall-clock time. Only
// two unlike UUIDs prove another boot: a UUID cannot be disproved by a
// boottime form, nor the reverse.
func CompareBootID(recorded, current string) BootIDComparison {
	if strings.EqualFold(recorded, current) || boottimeBootIDsMatch(recorded, current) {
		return BootIDMatch
	}
	if IsBootUUID(recorded) && IsBootUUID(current) {
		return BootIDMismatch
	}
	return BootIDUnknown
}

// IsBootUUID reports whether value has the UUID form of a boot id.
func IsBootUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, r := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if r != '-' {
				return false
			}
			continue
		}
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

func boottimeBootIDsMatch(first, second string) bool {
	firstTime, firstOK := parseBoottimeBootID(first)
	secondTime, secondOK := parseBoottimeBootID(second)
	if !firstOK || !secondOK {
		return false
	}
	secDelta := firstTime.Unix() - secondTime.Unix()
	if secDelta < -1 || secDelta > 1 {
		return false
	}
	return firstTime.Sub(secondTime) <= time.Second && secondTime.Sub(firstTime) <= time.Second
}

func parseBoottimeBootID(value string) (time.Time, bool) {
	seconds, nanos, ok := strings.Cut(value, ".")
	if !ok || seconds == "" || len(nanos) != 9 || strings.Contains(nanos, ".") {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	nsec, err := strconv.ParseInt(nanos, 10, 64)
	if err != nil || nsec < 0 || nsec >= int64(time.Second) {
		return time.Time{}, false
	}
	return time.Unix(sec, nsec), true
}

// LocalHolder is a recorded process identity stamped with this process's pid
// namespace. The record itself carries no namespace: the caller asserts it
// was made in this namespace, so a record from another namespace would be
// compared against an unrelated process with the same pid.
func LocalHolder(pid int, processStart, bootID string) HolderIdentity {
	return HolderIdentity{PID: pid, ProcessStart: processStart, BootID: bootID, PIDNamespace: pidNamespace()}
}

// ProcessStartUnix is the wall-clock second the holder's process started.
func ProcessStartUnix(h HolderIdentity) (int64, error) {
	t, err := processStartTime(h.ProcessStart)
	if err != nil {
		return 0, err
	}
	return t.Unix(), nil
}

// ProcessStartTime is when the holder's process started, at the precision
// the platform's start token records.
func ProcessStartTime(h HolderIdentity) (time.Time, error) {
	return processStartTime(h.ProcessStart)
}

// InspectHolder classifies a recorded holder against the live process:
// LeaseStale only when the holder is proven gone, LeaseValid when it is
// confirmed, and LeaseUnverified otherwise. A holder with only a pid is stale
// when that pid is not running and unverified when it is. A holder with no
// pid, or one read in another pid namespace than this process's (a sandbox),
// is unverified, never stale.
func InspectHolder(h HolderIdentity) (LeaseState, string) {
	if h.PID <= 0 {
		return LeaseUnverified, "holder has no pid"
	}
	if HolderFromOtherNamespace(h) {
		return LeaseUnverified, "holder pid was read in another pid namespace"
	}
	return classifyHolder(h, inspectProcess(h.PID))
}

// HolderFromOtherNamespace reports whether h was recorded with a pid in another
// pid namespace than this process's (a container or sandbox), so this process
// cannot inspect it. It is the condition SeatExitRefusal uses to name the
// container; the close --stop branches switch on it to keep their other texts.
func HolderFromOtherNamespace(h HolderIdentity) bool {
	if h.PID <= 0 {
		return false
	}
	current := pidNamespace()
	return h.PIDNamespace != current || containerNamespace(current) && holderFromOtherBoot(h)
}

// containerNamespace reports whether a pid namespace is a container's or
// sandbox's. Linux gives the machine's own namespace the same inode in every
// boot, but numbers containers from one small range, so an equal container
// number of another boot names another container.
func containerNamespace(namespace string) bool {
	return namespace != "" && namespace != "4026531836"
}

func holderFromOtherBoot(h HolderIdentity) bool {
	return CompareBootID(h.BootID, inspectProcess(os.Getpid()).BootID) == BootIDMismatch
}

// holderFromEndedContainer reports whether h ran in a container whose
// namespace number this container reuses: h started before the first process
// here. The kernel reuses a number only after the earlier namespace ended, so
// the process check still answers correctly for h.
func holderFromEndedContainer(h HolderIdentity) bool {
	if !containerNamespace(pidNamespace()) || HolderFromOtherNamespace(h) {
		return false
	}
	started, err := strconv.ParseUint(h.ProcessStart, 10, 64)
	first, firstErr := strconv.ParseUint(inspectProcess(1).StartToken, 10, 64)
	return err == nil && firstErr == nil && started < first
}

// SeatExitRefusal says what the user can do about a seat process not proven
// gone. A holder recorded in another pid namespace (a container or sandbox that
// shares the project folder) cannot be checked from here, so the refusal names
// the container and keeps the layout rather than telling the user to exit a
// harness they cannot reach. Any other cause keeps the plain refusal.
func SeatExitRefusal(handle string, h HolderIdentity, why string) error {
	if HolderFromOtherNamespace(h) {
		return fmt.Errorf("seat %s was started in another container or PID namespace, so AMQ cannot check from here whether it still runs (%s); run this command in the container or host that started it. If that container no longer exists, AMQ cannot prove the exit and keeps this layout; use another session name for new work", handle, why)
	}
	return fmt.Errorf("exit the harness for %s: %s", handle, why)
}

// maxProcessAncestry bounds the parent walk; a provider wrapper chain is a
// handful of processes deep.
const maxProcessAncestry = 64

// RunsUnderProcess reports whether this process is holder's process or
// descends from it within maxProcessAncestry ancestors, with holder's start
// token matching, so a reused pid does not count. Every parent edge of the
// walk is checked with stable identities, not only the last one: an
// intermediate parent that exits frees its pid for another process, and a
// walk that followed that pid would reach an unrelated holder.
func RunsUnderProcess(holder HolderIdentity) bool {
	return ProcessRunsUnder(os.Getpid(), holder)
}

// ProcessRunsUnder reports whether process pid is holder's process or
// descends from it, under the same rules as RunsUnderProcess.
func ProcessRunsUnder(pid int, holder HolderIdentity) bool {
	child := inspectProcess(pid)
	if !child.Running || child.StartToken == "" {
		return false
	}
	for depth := 0; child.PID > 0 && depth < maxProcessAncestry; depth++ {
		if child.PID == holder.PID {
			if child.StartToken != holder.ProcessStart {
				return false
			}
			state, _ := InspectHolder(holder)
			return state == LeaseValid
		}
		if child.PID == 1 {
			return false
		}
		parent, ok := verifiedParent(child)
		if !ok {
			return false
		}
		child = parent
	}
	return false
}

// Ancestors is this process's ancestors, nearest first, each with its
// identity, up to but not including pid 1. Every parent edge is checked as
// RunsUnderProcess checks it; the walk stops at the first edge it cannot
// prove, so each entry is a process this one runs under.
func Ancestors() []HolderIdentity {
	child := inspectProcess(os.Getpid())
	if !child.Running || child.StartToken == "" {
		return nil
	}
	var out []HolderIdentity
	for depth := 0; depth < maxProcessAncestry; depth++ {
		parent, ok := verifiedParent(child)
		if !ok || parent.PID <= 1 {
			break
		}
		out = append(out, HolderIdentity{PID: parent.PID, ProcessStart: parent.StartToken, BootID: parent.BootID, PIDNamespace: pidNamespace()})
		child = parent
	}
	return out
}

// DirectChild reports whether the kernel still identifies these two
// process incarnations as an immediate parent and child.
func DirectChild(parent, child HolderIdentity) bool {
	current := inspectProcess(child.PID)
	if !current.Running || current.StartToken != child.ProcessStart || child.ProcessStart == "" || current.BootID == "" || current.BootID != child.BootID {
		return false
	}
	p, ok := verifiedParent(current)
	return ok && p.PID == parent.PID && p.StartToken == parent.ProcessStart && p.BootID == parent.BootID
}

// verifiedParent is the process child descends from: child keeps its
// identity and its parent pid across the read of the parent. A parent that
// exits makes the kernel reparent child before its pid can be reused, so an
// unchanged parent pid means the process read under it is the real parent.
// An observation that cannot be made fails closed.
func verifiedParent(child processInfo) (processInfo, bool) {
	ppid, err := parentProcessID(child.PID)
	if err != nil || ppid <= 0 {
		return processInfo{}, false
	}
	parent := inspectProcess(ppid)
	if !parent.Running || parent.StartToken == "" || parent.BootID != child.BootID {
		return processInfo{}, false
	}
	again := inspectProcess(child.PID)
	if !again.Running || again.StartToken != child.StartToken || again.BootID != child.BootID {
		return processInfo{}, false
	}
	if ppidAgain, err := parentProcessID(child.PID); err != nil || ppidAgain != ppid {
		return processInfo{}, false
	}
	return parent, true
}

func writeLeaseRecord(root *fsq.DeliveryRoot, record leaseRecord) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = root.WriteFileAtomic(bindingDirectory, leaseFilename, data, 0o600)
	return err
}

func withLeaseInterlock(root *fsq.DeliveryRoot, fn func() error) error {
	file, err := openAdvisoryLock(root, filepath.Join(bindingDirectory, leaseLockFilename))
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if err := lockExclusive(file); err != nil {
		return err
	}
	defer func() { _ = lock.Unlock(file) }()
	return fn()
}

func lockExclusive(file *os.File) error {
	if err := lock.Lock(file); err != nil {
		return fmt.Errorf("acquire launch lease lock: %w", err)
	}
	return nil
}

func openAdvisoryLock(root *fsq.DeliveryRoot, rel string) (*os.File, error) {
	dir, name := filepath.Split(rel)
	file, err := root.OpenLockFile(strings.TrimSuffix(dir, string(filepath.Separator)), name, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if info.Mode().Perm() != 0o600 {
		_ = file.Close()
		return nil, fmt.Errorf("lock permissions are %04o, want 0600", info.Mode().Perm())
	}
	return file, nil
}

func generateNonce() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16]), nil
}

func newSecret() (uint64, error) {
	var buf [8]byte
	n, err := leaseRandomRead(buf[:])
	if err != nil {
		return 0, fmt.Errorf("generate lease secret: %w", err)
	}
	if n != len(buf) {
		return 0, fmt.Errorf("generate lease secret: short random read: got %d bytes, want %d", n, len(buf))
	}
	secret := binary.BigEndian.Uint64(buf[:])
	if secret == 0 {
		return 0, fmt.Errorf("generate lease secret: zero value")
	}
	if _, loaded := liveLeaseSecrets.Load(secret); loaded {
		return 0, fmt.Errorf("generate lease secret: collision")
	}
	return secret, nil
}

func evidenceOr(base string, err error) string {
	if err == nil {
		return base
	}
	return fmt.Sprintf("%s: %v", base, err)
}
