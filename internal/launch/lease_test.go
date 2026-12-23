package launch

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func mustAcquireLease(t *testing.T, root *fsq.DeliveryRoot) *Lease {
	t.Helper()
	lease, err := AcquireLease(root, "nonce-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Release() })
	return lease
}

func TestAcquireLeaseExclusiveAndRelease(t *testing.T) {
	_, root := openTestRoot(t)
	first := mustAcquireLease(t, root)
	_, err := AcquireLease(root, "nonce-other")
	var held *LeaseHeldError
	if !errors.As(err, &held) {
		t.Fatalf("second acquire = %v, want LeaseHeldError", err)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireLease(root, "nonce-next")
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Release(); err != nil {
		t.Fatal(err)
	}
}

func registeredLeaseRoot(t *testing.T) (*fsq.DeliveryRoot, string) {
	t.Helper()
	base := t.TempDir()
	dir := filepath.Join(base, "collab")
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(dir, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := zapgate.SlotAdd(base, t.TempDir(), "demo", "incarnation"); err != nil {
		t.Fatal(err)
	}
	return root, base
}

// agent-message-queue-524y: registration blocked a managed seat's own lease.
func TestSeatLeaseAdmitsRegisteredSlot(t *testing.T) {
	root, base := registeredLeaseRoot(t)
	for _, nonce := range []string{"seat-start", "seat-restart"} {
		if err := AwaitParentLaunch(root, nonce); err != nil {
			t.Fatalf("%s: %v", nonce, err)
		}
	}
	if err := zapgate.Pause(base); err != nil {
		t.Fatal(err)
	}
	var refusal *zapgate.Refusal
	if err := AwaitParentLaunch(root, "seat-paused"); !errors.As(err, &refusal) || refusal.State != zapgate.StateClosed {
		t.Fatalf("paused seat acquire = %v, want ZAP_GATE_CLOSED", err)
	}
}

// PR #2907 R1: an outer-admitted caller must not read a closing gate again.
func TestSeatLeaseBorrowsOuterAdmissionDuringClosing(t *testing.T) {
	root, base := registeredLeaseRoot(t)
	outer, err := zapgate.Admit(base)
	if err != nil {
		t.Fatal(err)
	}
	paused := make(chan error, 1)
	go func() { paused <- zapgate.Pause(base) }()
	marker, present, err := zapgate.LoadMarker(base)
	if err != nil || !present {
		t.Fatalf("LoadMarker = present %v, err %v", present, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		select {
		case err := <-paused:
			t.Fatalf("Pause finished before the lease acquisition: %v", err)
		default:
		}
		state, err := zapgate.ReadGate(marker.Control)
		if err != nil {
			t.Fatal(err)
		}
		if state.State == zapgate.StateClosing {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Pause did not reach closing state")
		}
		time.Sleep(time.Millisecond)
	}
	acquire := func(root *fsq.DeliveryRoot, nonce string, outer *zapgate.Handle) (*Lease, error) {
		return AcquireLease(root, nonce, outer)
	}
	lease, err := acquire(root, "outer-admitted", outer)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	outer.Release()
	select {
	case err := <-paused:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Pause remained blocked after the outer admission was released")
	}
}

// PR #2907 R1: a failed durable release must not retain LOCK_SH.
func TestSeatLeaseReleaseErrorDropsOwnedAdmission(t *testing.T) {
	root, base := registeredLeaseRoot(t)
	lease, err := AcquireLease(root, "release-error")
	if err != nil {
		t.Fatal(err)
	}
	if err := removeLeaseRecord(root); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err == nil {
		t.Fatal("Release succeeded after the lease record was removed")
	}
	paused := make(chan error, 1)
	go func() { paused <- zapgate.Pause(base) }()
	select {
	case err := <-paused:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Pause remained blocked after Release failed")
	}
}

// PR #2907 R2: a released borrowed handle must not borrow a sibling's admission.
func TestSeatLeaseRejectsReleasedOuterAdmission(t *testing.T) {
	root, base := registeredLeaseRoot(t)
	outer, err := zapgate.Admit(base)
	if err != nil {
		t.Fatal(err)
	}
	outer.Release()
	sibling, err := zapgate.Admit(base)
	if err != nil {
		t.Fatal(err)
	}
	defer sibling.Release()
	lease, err := AcquireLease(root, "released-outer", outer)
	if err == nil {
		_ = lease.Release()
		t.Fatal("AcquireLease accepted a released outer admission")
	}
}

func TestStaleLeaseIsReplaceableAfterCrash(t *testing.T) {
	dir, root := openTestRoot(t)
	if err := os.MkdirAll(filepath.Dir(leasePath(dir)), 0o700); err != nil {
		t.Fatal(err)
	}
	writeHostileLease(t, dir, leaseRecord{
		Version:     LeaseVersion,
		Holder:      HolderIdentity{PID: 1 << 30, ProcessStart: "1.000000000", BootID: "boot"},
		LaunchNonce: "dead-nonce",
	}, 0o600)
	lease, err := AcquireLease(root, "recovered")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Release() })
	if lease.LaunchNonce() != "recovered" {
		t.Fatalf("nonce = %q", lease.LaunchNonce())
	}
}

func TestUnverifiedHolderFailsClosed(t *testing.T) {
	dir, root := openTestRoot(t)
	if err := os.MkdirAll(filepath.Dir(leasePath(dir)), 0o700); err != nil {
		t.Fatal(err)
	}
	writeHostileLease(t, dir, leaseRecord{
		Version:     LeaseVersion,
		Holder:      HolderIdentity{PID: 1, ProcessStart: "1.000000000", BootID: "boot"},
		LaunchNonce: "unverified-nonce",
	}, 0o600)
	old := inspectProcess
	inspectProcess = func(pid int) processInfo {
		if pid == os.Getpid() {
			return old(pid)
		}
		return processInfo{PID: pid, Running: true, InspectError: errors.New("start token unavailable")}
	}
	t.Cleanup(func() { inspectProcess = old })
	_, err := AcquireLease(root, "should-not-win")
	var unverified *LeaseUnverifiedError
	if !errors.As(err, &unverified) {
		t.Fatalf("acquire = %v, want LeaseUnverifiedError", err)
	}
	got, err := os.ReadFile(leasePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "unverified-nonce") {
		t.Fatalf("unverified acquire mutated lease: %s", got)
	}
}

func TestLeaseSymlinkAndPermissiveModeRefused(t *testing.T) {
	dir, root := openTestRoot(t)
	path := leasePath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	self := inspectProcess(os.Getpid())
	writeHostileLease(t, dir, leaseRecord{
		Version:     LeaseVersion,
		Holder:      HolderIdentity{PID: os.Getpid(), ProcessStart: self.StartToken, BootID: self.BootID},
		LaunchNonce: "permissive",
	}, 0o644)
	if _, err := AcquireLease(root, "nope"); err == nil || !strings.Contains(err.Error(), "permissions") {
		t.Fatalf("0644 acquire = %v", err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "lease.json")
	if err := os.WriteFile(outside, []byte(`{"version":1,"holder":{"pid":1},"launch_nonce":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLease(root, "nope"); err == nil {
		t.Fatal("symlink lease was acquired")
	}
}

func TestWriteBindingRequiresLiveLease(t *testing.T) {
	_, root := openTestRoot(t)
	record := validBinding()
	if err := WriteBinding(root, nil, record); err == nil {
		t.Fatal("nil lease wrote a binding")
	}
	if err := WriteBinding(root, &Lease{}, record); err == nil {
		t.Fatal("forged empty lease wrote a binding")
	}
	lease := mustAcquireLease(t, root)
	if err := WriteBinding(root, &Lease{root: root, nonce: lease.LaunchNonce(), holder: lease.holder, secret: 99}, record); err == nil {
		t.Fatal("forged secret wrote a binding")
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := WriteBinding(root, lease, record); err == nil {
		t.Fatal("released lease wrote a binding")
	}
}

func writeHostileLease(t *testing.T, dir string, record leaseRecord, mode os.FileMode) {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leasePath(dir), data, mode); err != nil {
		t.Fatal(err)
	}
}

// Regression (pre-merge review of the 1uk.1 design): the ancestry walk read
// each parent pid once and checked only the holder it reached, so a parent
// that exited between reads, its pid then naming an unrelated process, was
// accepted as this process's ancestor. The kernel reparents this process
// when its parent exits; a parent pid that changes across the walk refuses.
func TestRunsUnderProcessRefusesAParentThatExitedDuringTheWalk(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process ancestry is unavailable on this platform")
	}
	parent, err := HolderOf(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	if !RunsUnderProcess(parent) {
		t.Fatalf("RunsUnderProcess(real parent %+v) = false", parent)
	}
	old := parentProcessID
	reads := 0
	parentProcessID = func(pid int) (int, error) {
		if pid == os.Getpid() {
			if reads++; reads > 1 {
				return 1, nil // reparented: the parent exited
			}
		}
		return old(pid)
	}
	t.Cleanup(func() { parentProcessID = old })
	if RunsUnderProcess(parent) {
		t.Fatalf("RunsUnderProcess(%+v) = true after the parent exited during the walk", parent)
	}
}

// Review of the restart one-writer change: a boot id recorded in the
// kern.boottime form read as a mismatch against the UUID form, so a live
// restart requester was retired as exited.
func TestHolderWithBoottimeBootIDIsNotStaleUnderUUIDReader(t *testing.T) {
	recorded := HolderIdentity{PID: 4242, ProcessStart: "1794000000.000000001", BootID: "1793990000.123456789"}
	live := processInfo{PID: 4242, Running: true, StartToken: recorded.ProcessStart, BootID: "3717AE7D-3DED-40B5-9FB5-CD431E540BA6"}
	if state, evidence := classifyHolder(recorded, live); state != LeaseUnverified {
		t.Fatalf("classifyHolder = %v (%s), want unverified", state, evidence)
	}
	// Review of the one-writer change: with mixed boot-id forms after a
	// reboot, a pid now owned by another process (another start) must still
	// read stale, or a dead holder blocks a launch for as long as that pid
	// lives.
	live.StartToken = "1794100000.000000002"
	if state, evidence := classifyHolder(recorded, live); state != LeaseStale {
		t.Fatalf("classifyHolder with another start = %v (%s), want stale", state, evidence)
	}
}

func TestLeaseRefusesReservationThroughSessionAlias(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "alpha"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("alpha", filepath.Join(base, "gamma")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	open := func(path string) *fsq.DeliveryRoot {
		identity, err := fsq.SnapshotDeliveryRoot(path)
		if err != nil {
			t.Fatal(err)
		}
		root, err := fsq.OpenDeliveryRoot(path, identity)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		return root
	}
	if err := WriteDeclaredReservation(open(base), "alpha"); err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(open(filepath.Join(base, "gamma")), "")
	if err == nil {
		_ = lease.Release()
		t.Fatal("a symlink alias bypassed the base reservation")
	}
	if !strings.Contains(err.Error(), "declared team name reservation") {
		t.Fatalf("alias lease refusal = %v", err)
	}
}
