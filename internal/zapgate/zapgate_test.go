package zapgate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestSlotLifecycle: SlotAdd stamps the base and its direct children;
// Pause closes the gate and admits refuse; Resume reopens.
func TestSlotLifecycle(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	// P0-1: child is any direct directory with agents/, not just session*.
	child := filepath.Join(base, "collab")
	if err := os.MkdirAll(filepath.Join(child, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatalf("SlotAdd: %v", err)
	}
	if _, present, err := LoadMarker(base); err != nil || !present {
		t.Fatalf("base marker: present=%v err=%v", present, err)
	}
	if _, present, err := LoadMarker(child); err != nil || !present {
		t.Fatalf("child marker: present=%v err=%v", present, err)
	}

	// Second add refuses.
	if err := SlotAdd(base, t.TempDir(), "env-2", "inc-2"); !errors.Is(err, ErrAlreadyBound) {
		t.Fatalf("second SlotAdd = %v, want ErrAlreadyBound", err)
	}

	// Admission on the base and the child succeeds while open.
	h, err := Admit(base)
	if err != nil {
		t.Fatalf("Admit open base: %v", err)
	}
	if h.Env() != "env-1" {
		t.Fatalf("handle env = %q, want env-1", h.Env())
	}
	h.Release()
	h, err = Admit(child)
	if err != nil {
		t.Fatalf("Admit open child: %v", err)
	}
	h.Release()

	// Pause closes.
	if err := Pause(base); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	_, err = Admit(base)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Admit closed = %v, want *Refusal", err)
	}
	if refusal.State != StateClosed || refusal.Reason != ReasonManualPause {
		t.Fatalf("refusal = %+v", refusal)
	}

	// Resume reopens.
	if err := Resume(base); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	h, err = Admit(base)
	if err != nil {
		t.Fatalf("Admit resumed: %v", err)
	}
	h.Release()

	// An unregistered root admits with no marker.
	plain := t.TempDir()
	h, err = Admit(plain)
	if err != nil {
		t.Fatalf("Admit unregistered: %v", err)
	}
	h.Release()
}

// TestBindingCopied: a copied root's marker path mismatches.
func TestBindingCopied(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	// Copy the root by reading + recreating the marker in a fresh directory.
	copyDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(copyDir, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(BindingPath(base))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(BindingPath(copyDir), data, 0o600); err != nil {
		t.Fatal(err)
	}
	var copied *BindingCopiedError
	if _, err := Admit(copyDir); !errors.As(err, &copied) {
		t.Fatalf("Admit copied = %v, want *BindingCopiedError", err)
	}
}

// TestBindingTokenDevChange: a stored token with another st_dev and the
// same file id still matches (P0-2).
func TestBindingTokenDevChange(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	// Read the marker, change the dev in the token, rewrite.
	m, present, err := LoadMarker(base)
	if err != nil || !present {
		t.Fatal("marker missing")
	}
	// The token is "v1:<goos>:<hex-dev>:<hex-ino>". Change dev.
	// SamePersistedTreeIdentity compares ino only on unix.
	m.RootToken = "v1:darwin:deadbeef:" + tokenIno(m.RootToken)
	data, _ := json.Marshal(m)
	if err := os.WriteFile(BindingPath(base), data, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := Admit(base)
	if err != nil {
		t.Fatalf("Admit with changed dev = %v, want success", err)
	}
	h.Release()
}

// tokenIno extracts the hex-ino component from a tree identity token.
func tokenIno(token string) string {
	// v1:<goos>:<hex-dev>:<hex-ino>
	for i := len(token) - 1; i >= 0; i-- {
		if token[i] == ':' {
			return token[i+1:]
		}
	}
	return "0"
}

// TestPauseRefusesNonManualReason: pause on a transfer-fence gate refuses.
func TestPauseRefusesNonManualReason(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	if err := WriteGate(control, Gate{State: StateClosed, Reason: ReasonTransferFence}); err != nil {
		t.Fatal(err)
	}
	err := Pause(base)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Pause transfer-fence = %v, want *Refusal", err)
	}
	if refusal.Reason != ReasonTransferFence {
		t.Fatalf("refusal = %+v", refusal)
	}
}

// TestResumeRefusesTransferFence: resume refuses a non-manual-pause reason.
func TestResumeRefusesTransferFence(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	if err := WriteGate(control, Gate{State: StateClosed, Reason: ReasonTransferFence}); err != nil {
		t.Fatal(err)
	}
	err := Resume(base)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Resume transfer-fence = %v, want *Refusal", err)
	}
	if refusal.Reason != ReasonTransferFence {
		t.Fatalf("refusal = %+v", refusal)
	}
}

// TestSlotAddPartialRollback: a child that already has a marker refuses
// before anything is written (P1-3).
func TestSlotAddPartialRollback(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	child := filepath.Join(base, "existing")
	if err := os.MkdirAll(filepath.Join(child, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(child, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Pre-existing marker on the child.
	if err := os.WriteFile(BindingPath(child), []byte(`{"env":"other"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := SlotAdd(base, control, "env-1", "inc-1")
	if !errors.Is(err, ErrAlreadyBound) {
		t.Fatalf("SlotAdd with existing child marker = %v, want ErrAlreadyBound", err)
	}
	// Base must NOT have a marker (nothing written).
	if _, present, _ := LoadMarker(base); present {
		t.Fatal("base marker must not exist after refused SlotAdd")
	}
	// Gate must NOT exist.
	if _, err := os.Stat(filepath.Join(control, GateName)); !os.IsNotExist(err) {
		t.Fatal("gate must not exist after refused SlotAdd")
	}
}

// TestStatusRoundTrips verifies Status returns the gate and marker.
func TestStatusRoundTrips(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	g, m, err := Status(base)
	if err != nil {
		t.Fatal(err)
	}
	if g.State != StateOpen || m.Env != "env-1" || m.Incarnation != "inc-1" {
		t.Fatalf("Status = gate %+v marker %+v", g, m)
	}
	// Control must be absolute (P1-4).
	if !filepath.IsAbs(m.Control) {
		t.Fatalf("control path not absolute: %s", m.Control)
	}
	// RootPath must be canonical.
	if m.RootPath == "" {
		t.Fatal("root_path must not be empty")
	}
	// RootToken must not be empty.
	if m.RootToken == "" {
		t.Fatal("root_token must not be empty")
	}
}

// TestDirectChildRootsPredicate: any direct directory with agents/ is a
// child, regardless of name (P0-1).
func TestDirectChildRootsPredicate(t *testing.T) {
	base := t.TempDir()
	// Various names that classifySessionChild would accept.
	for _, name := range []string{"collab", "cos", "factory", "check", "session2"} {
		if err := os.MkdirAll(filepath.Join(base, name, "agents"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A directory without agents/ is not a child.
	if err := os.MkdirAll(filepath.Join(base, "not-a-child"), 0o700); err != nil {
		t.Fatal(err)
	}
	children, err := directChildRoots(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 5 {
		t.Fatalf("expected 5 children, got %d: %v", len(children), children)
	}
}

// TestWriterLeaseBlocksPause: a held writer lease makes pause refuse
// WRITERS_ACTIVE with no gate change.
func TestWriterLeaseBlocksPause(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	// Acquire a writer lease.
	lease, err := AcquireWriterLease(base)
	if err != nil {
		t.Fatalf("AcquireWriterLease: %v", err)
	}
	// Pause refuses WRITERS_ACTIVE.
	err = Pause(base)
	var wa *WritersActiveError
	if !errors.As(err, &wa) {
		t.Fatalf("Pause with writer = %v, want *WritersActiveError", err)
	}
	// Gate unchanged.
	g, _, _ := Status(base)
	if g.State != StateOpen {
		t.Fatalf("gate changed: %+v", g)
	}
	// Release the lease; pause succeeds.
	lease.Release()
	if err := Pause(base); err != nil {
		t.Fatalf("Pause after release: %v", err)
	}
}

// TestWriterLeaseRefusesClosedGate: a lease holder's start function exits
// on a closed gate.
func TestWriterLeaseRefusesClosedGate(t *testing.T) {
	base := t.TempDir()
	control := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SlotAdd(base, control, "env-1", "inc-1"); err != nil {
		t.Fatal(err)
	}
	if err := Pause(base); err != nil {
		t.Fatal(err)
	}
	_, err := AcquireWriterLease(base)
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("AcquireWriterLease closed = %v, want *Refusal", err)
	}
}
