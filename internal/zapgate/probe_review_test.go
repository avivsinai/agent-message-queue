package zapgate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func probeFamily(t *testing.T, children ...string) (base, control string) {
	t.Helper()
	base = t.TempDir()
	control = t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range children {
		if err := os.MkdirAll(filepath.Join(base, c, "agents"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return base, control
}

// A companion lease on an unregistered root is visible to slot add:
// slot add refuses WRITERS_ACTIVE while the lease is held.
func TestProbeUnregisteredLeaseInvisibleToPause(t *testing.T) {
	base, control := probeFamily(t)
	lease, err := AcquireWriterLease(base) // companion start before slot add
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := SlotAdd(base, control, "e", "i"); err == nil {
		t.Fatal("slot add must refuse WRITERS_ACTIVE while a lease is held")
	}
}

// slot add never probes zap-writers.lock.
func TestProbeSlotAddIgnoresHeldWriterLock(t *testing.T) {
	base, control := probeFamily(t, "s1")
	_ = os.MkdirAll(filepath.Join(base, "s1", "meta"), 0o700)
	f, err := os.OpenFile(filepath.Join(base, "s1", "meta", WritersLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.LockShared(f); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := SlotAdd(base, control, "e", "i"); err == nil {
		t.Errorf("BUG: slot add succeeded with a held writer lease in a family root")
	}
}

// pause --root <child> probes only the child's own subtree, not the base or siblings.
func TestProbePauseViaChildIgnoresBaseLease(t *testing.T) {
	base, control := probeFamily(t, "s1")
	if err := SlotAdd(base, control, "e", "i"); err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireWriterLease(base)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := Pause(filepath.Join(base, "s1")); err == nil {
		t.Errorf("BUG: pause --root child succeeded while base holds a writer lease")
	}
}

// slot add with a relative --root stores a relative root_path; every absolute
// admission then refuses BINDING_COPIED.
func TestProbeRelativeRootStoresRelativePath(t *testing.T) {
	dir := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "q", "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if err := SlotAdd("q", control, "e", "i"); err != nil {
		t.Fatal(err)
	}
	m, _, _ := LoadMarker("q")
	t.Logf("root_path=%q", m.RootPath)
	h, err := Admit(filepath.Join(dir, "q"))
	defer h.Release()
	if err != nil {
		t.Errorf("BUG: absolute admission after relative slot add: %v", err)
	}
}

// A child created after slot add by any path other than session create
// (coop init/exec, launch, init --root base/x, amq-remote up) has no marker;
// it is admitted unregistered under a closed gate.
func TestProbeLateChildBypassesClosedGate(t *testing.T) {
	base, control := probeFamily(t)
	if err := SlotAdd(base, control, "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := Pause(base); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(base, "late")
	_ = os.MkdirAll(filepath.Join(child, "agents"), 0o700)
	h, err := Admit(child)
	if err == nil {
		h.Release()
		t.Errorf("BUG: child created after slot add admitted on a closed gate")
	}
}

// AdmitAll dedupes by env before VerifyBinding: a copied root in the same env
// skips the BINDING_COPIED check.
func TestProbeAdmitAllSkipsCopiedSecondRoot(t *testing.T) {
	base, control := probeFamily(t)
	if err := SlotAdd(base, control, "e", "i"); err != nil {
		t.Fatal(err)
	}
	cp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(cp, "meta"), 0o700)
	data, _ := os.ReadFile(BindingPath(base))
	_ = os.WriteFile(BindingPath(cp), data, 0o600)
	if _, err := Admit(cp); err == nil {
		t.Fatal("single admit should refuse copy")
	}
	hs, err := AdmitAll(base, cp)
	if err == nil {
		for _, h := range hs {
			h.Release()
		}
		t.Errorf("BUG: AdmitAll admitted a copied root (dedupe before verify)")
	}
}
